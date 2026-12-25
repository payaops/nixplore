package catalog

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	nx "nixplore/internal/nixexpr"
)

// TypeKind is the editor and checker category of an option type.
type TypeKind string

// Type kinds.
const (
	TBool    TypeKind = "bool"
	TInt     TypeKind = "int"
	TFloat   TypeKind = "float"
	TString  TypeKind = "string"
	TLines   TypeKind = "lines"
	TPath    TypeKind = "path"
	TPackage TypeKind = "package"
	TEnum    TypeKind = "enum"
	TList    TypeKind = "list"
	TAttrs   TypeKind = "attrs"
	TAny     TypeKind = "any"
)

// Type is a parsed option type description.
type Type struct {
	Kind     TypeKind `json:"kind"`
	Nullable bool     `json:"nullable,omitempty"`
	Enum     []any    `json:"enum,omitempty"`
	Elem     *Type    `json:"elem,omitempty"`
	Min      *int64   `json:"min,omitempty"`
	Max      *int64   `json:"max,omitempty"`
	NonEmpty bool     `json:"non_empty,omitempty"`
}

var (
	between    = regexp.MustCompile(`between (-?\d+) and (-?\d+)`)
	intTypes   = regexp.MustCompile(`^(signed integer|unsigned integer, meaning >=0|positive integer, meaning >0|(8|16|32) bit (un)?signed integer; between -?\d+ and -?\d+ \(both inclusive\)|integer between -?\d+ and -?\d+ \(both inclusive\)|TCP port.*|port)$`)
	floatTypes = regexp.MustCompile(`^(floating point number|signed integer or floating point number|integer or floating point number.*|(nonnegative|positive) integer or floating point number, meaning .*)$`)
	strTypes   = regexp.MustCompile(`^(string|non-empty string|string without spaces|string, not containing.*|string matching the pattern .*|\(optionally newline-terminated\) single-line string|non-empty string .*|strings? concatenated with (?:"[^n]*"|".{0,1}"|""))$`)
	enumItem   = regexp.MustCompile(`^("(?:[^"\\]|\\.)*"|-?\d+|true|false|<null>|null)(?:, |$)`)
)

// ParseType interprets the type description from the option documentation.
// Anything it does not understand becomes TAny, which accepts every value.
func ParseType(s string) Type {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "null or "); ok {
		t := ParseType(unwrap(rest))
		t.Nullable = true
		return t
	}
	s = unwrap(s)
	switch {
	case s == "boolean":
		return Type{Kind: TBool}
	case intTypes.MatchString(s):
		t := Type{Kind: TInt}
		lo, hi := int64(0), int64(0)
		if m := between.FindStringSubmatch(s); m != nil {
			lo, _ = strconv.ParseInt(m[1], 10, 64)
			hi, _ = strconv.ParseInt(m[2], 10, 64)
			t.Min, t.Max = &lo, &hi
		} else if strings.HasPrefix(s, "unsigned") {
			t.Min = &lo
		} else if strings.HasPrefix(s, "positive") {
			lo = 1
			t.Min = &lo
		}
		return t
	case floatTypes.MatchString(s):
		return Type{Kind: TFloat}
	case s == `strings concatenated with "\n"`:
		return Type{Kind: TLines}
	case strTypes.MatchString(s):
		return Type{Kind: TString, NonEmpty: strings.HasPrefix(s, "non-empty")}
	case s == "absolute path", s == "path", s == "path in the Nix store", strings.HasPrefix(s, "absolute path") && !strings.Contains(s, " or "):
		return Type{Kind: TPath}
	case s == "package", s == "shell package", s == "package with provided sessions", s == "package-like":
		return Type{Kind: TPackage}
	case strings.HasPrefix(s, "one of "), strings.HasPrefix(s, "value "):
		if e := enumValues(s); e != nil {
			return Type{Kind: TEnum, Enum: e}
		}
	case strings.HasPrefix(s, "list of "):
		rest := strings.TrimPrefix(s, "list of ")
		if topLevelOr(rest) {
			break
		}
		e := ParseType(unwrap(rest))
		return Type{Kind: TList, Elem: &e}
	case strings.HasPrefix(s, "non-empty (list of ") && strings.HasSuffix(s, ")"):
		e := ParseType(unwrap(s[len("non-empty (list of ") : len(s)-1]))
		return Type{Kind: TList, Elem: &e, NonEmpty: true}
	case s == "submodule", s == "attribute set", s == "open submodule", s == "lazy attribute set",
		strings.HasPrefix(s, "open submodule of "), s == "attribute set of anything":
		return Type{Kind: TAttrs}
	case strings.HasPrefix(s, "attribute set of "), strings.HasPrefix(s, "lazy attribute set of "):
		_, rest, _ := strings.Cut(s, "attribute set of ")
		if topLevelOr(rest) {
			break
		}
		e := ParseType(unwrap(rest))
		return Type{Kind: TAttrs, Elem: &e}
	}
	return Type{Kind: TAny}
}

// unwrap removes one pair of parentheses that spans the whole string.
func unwrap(s string) string {
	if !strings.HasPrefix(s, "(") || !strings.HasSuffix(s, ")") {
		return s
	}
	depth := 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 && i != len(s)-1 {
				return s
			}
		}
	}
	return s[1 : len(s)-1]
}

// topLevelOr reports a union outside parentheses and quotes.
func topLevelOr(s string) bool {
	depth, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && quoted:
			i++
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && strings.HasPrefix(s[i:], " or "):
			return true
		}
	}
	return false
}

func enumValues(s string) []any {
	s = strings.TrimPrefix(s, "one of ")
	if rest, ok := strings.CutPrefix(s, "value "); ok {
		s = strings.TrimSuffix(rest, " (singular enum)")
	}
	var out []any
	for s != "" {
		m := enumItem.FindStringSubmatch(s)
		if m == nil {
			return nil
		}
		switch lit := m[1]; {
		case lit[0] == '"':
			var v string
			if json.Unmarshal([]byte(lit), &v) != nil {
				return nil
			}
			out = append(out, v)
		case lit == "true", lit == "false":
			out = append(out, lit == "true")
		case strings.Contains(lit, "null"):
			out = append(out, nil)
		default:
			n, _ := strconv.ParseInt(lit, 10, 64)
			out = append(out, n)
		}
		s = s[len(m[0]):]
	}
	return out
}

// TakesFile reports whether an option of this type can be set to a file, or to
// a list of files.
func (t Type) TakesFile() bool {
	switch t.Kind {
	case TString, TPath, TLines, TAny:
		return true
	case TList:
		return t.Elem == nil || t.Elem.Kind != TList && t.Elem.TakesFile()
	}
	return false
}

// Check reports why value does not fit the type, or an empty string. Code
// expressions always pass, since only evaluation can tell.
func (t Type) Check(value json.RawMessage) string {
	var v any
	d := json.NewDecoder(strings.NewReader(string(value)))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return "is not valid JSON"
	}
	return t.check(v)
}

func (t Type) check(v any) string {
	if m, ok := v.(map[string]any); ok && len(m) == 1 && m[nx.RawKey] != nil {
		return ""
	}
	if v == nil {
		if t.Nullable || t.Kind == TAny {
			return ""
		}
		return "cannot be null"
	}
	switch t.Kind {
	case TBool:
		if _, ok := v.(bool); !ok {
			return "must be true or false"
		}
	case TInt:
		n, ok := v.(json.Number)
		if !ok {
			return "must be a whole number"
		}
		i, err := n.Int64()
		if err != nil {
			return "must be a whole number"
		}
		if t.Min != nil && i < *t.Min {
			return fmt.Sprintf("must be at least %d", *t.Min)
		}
		if t.Max != nil && i > *t.Max {
			return fmt.Sprintf("must be at most %d", *t.Max)
		}
	case TFloat:
		if _, ok := v.(json.Number); !ok {
			return "must be a number"
		}
	case TString, TLines, TPath:
		s, ok := v.(string)
		if !ok {
			return "must be text"
		}
		if t.NonEmpty && s == "" {
			return "cannot be empty"
		}
		if t.Kind == TPath && !strings.HasPrefix(s, "/") {
			return "must be an absolute path"
		}
	case TPackage:
		return `must be a package expression, such as pkgs.hello`
	case TEnum:
		for _, e := range t.Enum {
			if fmt.Sprint(e) == fmt.Sprint(v) {
				return ""
			}
		}
		var names []string
		for _, e := range t.Enum {
			names = append(names, fmt.Sprint(e))
		}
		return "must be one of: " + strings.Join(names, ", ")
	case TList:
		l, ok := v.([]any)
		if !ok {
			return "must be a list"
		}
		if t.NonEmpty && len(l) == 0 {
			return "cannot be empty"
		}
		if t.Elem != nil {
			for _, x := range l {
				if why := t.Elem.check(x); why != "" {
					return "every item " + why
				}
			}
		}
	case TAttrs:
		m, ok := v.(map[string]any)
		if !ok {
			return "must be an attribute set"
		}
		if t.Elem != nil {
			for k, x := range m {
				if why := t.Elem.check(x); why != "" {
					return k + " " + why
				}
			}
		}
	}
	return ""
}

// Convert guesses what somebody meant by a value of the wrong type, such as
// "yes" for a boolean, 80 for text or one name for a list of names.
func (t Type) Convert(value json.RawMessage) (json.RawMessage, bool) {
	var v any
	d := json.NewDecoder(strings.NewReader(string(value)))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return nil, false
	}
	accept := func(x json.RawMessage, err error) (json.RawMessage, bool) {
		return x, err == nil && t.Check(x) == ""
	}
	if l, ok := v.([]any); ok {
		if t.Kind != TList || t.Elem == nil {
			return nil, false
		}
		items := make([]json.RawMessage, len(l))
		for i, x := range l {
			data, err := json.Marshal(x)
			if err != nil {
				return nil, false
			}
			if items[i] = data; t.Elem.Check(data) != "" {
				if items[i], ok = t.Elem.Convert(data); !ok {
					return nil, false
				}
			}
		}
		return accept(json.Marshal(items))
	}
	if _, ok := v.(map[string]any); ok || v == nil {
		return nil, false
	}
	switch text := fmt.Sprint(v); t.Kind {
	case TList:
		if t.Elem == nil {
			return nil, false
		}
		if t.Elem.Check(value) != "" {
			var ok bool
			if value, ok = t.Elem.Convert(value); !ok {
				return nil, false
			}
		}
		return accept(json.Marshal([]json.RawMessage{value}))
	case TEnum:
		for _, e := range t.Enum {
			if strings.EqualFold(fmt.Sprint(e), text) {
				return accept(json.Marshal(e))
			}
		}
		return nil, false
	case TAttrs, TAny:
		return nil, false
	default:
		return accept(t.ParseInput(text))
	}
}

// ParseInput converts text typed by a person into a JSON value that fits the
// type. Input that is neither plain data nor valid for the type is an error.
func (t Type) ParseInput(s string) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(s)
	encode := func(v any) (json.RawMessage, error) { return json.Marshal(v) }
	code := func() (json.RawMessage, error) {
		if err := nx.CheckExpr(trimmed); err != nil {
			return nil, err
		}
		return encode(map[string]string{nx.RawKey: trimmed})
	}
	if t.Nullable && trimmed == "null" {
		return encode(nil)
	}
	switch t.Kind {
	case TBool:
		switch strings.ToLower(trimmed) {
		case "true", "yes", "on", "1":
			return encode(true)
		case "false", "no", "off", "0":
			return encode(false)
		}
	case TInt:
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return encode(n)
		}
	case TFloat:
		if n, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return encode(n)
		}
	case TString:
		return encode(unquote(trimmed))
	case TPath:
		if !strings.HasPrefix(trimmed, "./") && !strings.Contains(trimmed, "${") {
			return encode(unquote(trimmed))
		}
	case TLines:
		return encode(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n") + "\n")
	case TEnum:
		for _, e := range t.Enum {
			if fmt.Sprint(e) == unquote(trimmed) {
				return encode(e)
			}
		}
		return nil, fmt.Errorf("%s", t.check(unquote(trimmed)))
	case TList:
		if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "with ") {
			if json.Valid([]byte(trimmed)) {
				return json.RawMessage(trimmed), nil
			}
			return code()
		}
		if t.Elem == nil || t.Elem.Kind == TAttrs || t.Elem.Kind == TAny || t.Elem.Kind == TList {
			return code()
		}
		items := []json.RawMessage{}
		sep := func(r rune) bool { return r == '\n' || r == '\r' }
		if !strings.Contains(trimmed, "\n") {
			sep = func(r rune) bool { return r == ',' || t.Elem.Kind != TString && r == ' ' }
		}
		for _, x := range strings.FieldsFunc(trimmed, sep) {
			if x = strings.TrimSpace(x); x == "" {
				continue
			}
			item, err := t.Elem.ParseInput(x)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return encode(items)
	case TPackage:
		if !strings.ContainsAny(trimmed, " .({") {
			trimmed = "pkgs." + trimmed
		}
		return code()
	case TAttrs, TAny:
		var v any
		if json.Unmarshal([]byte(trimmed), &v) == nil {
			return json.RawMessage(trimmed), nil
		}
		return code()
	}
	if trimmed == "" {
		return nil, fmt.Errorf("a value is required")
	}
	// Not plain data for this type: accept it when it is an expression.
	if _, err := code(); err != nil || nx.IsIdent(trimmed) {
		if why := t.check(trimmed); why != "" {
			return nil, fmt.Errorf("the value %s", why)
		}
	}
	return code()
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var v string
		if json.Unmarshal([]byte(s), &v) == nil {
			return v
		}
	}
	return s
}
