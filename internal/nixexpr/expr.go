// Package nixexpr models Nix expressions and prints them in the style of
// nixfmt (RFC 166), so generated code never needs a formatter pass.
//
// Values coming from users are always represented as data (Str, Bool, List …)
// and escaped by the printer. The only way to inject literal Nix code is Raw,
// which callers must validate with CheckExpr first.
package nixexpr

import (
	"math"
	"strconv"
	"strings"
)

// Expr is a node of a Nix expression.
type Expr interface{ isExpr() }

type (
	// Null is the null literal.
	Null struct{}
	// Bool is true or false.
	Bool bool
	// Int is an integer literal.
	Int int64
	// Float is a floating point literal.
	Float float64
	// Str is a string literal. The printer picks "…" or ''…'' and escapes it.
	Str string
	// Path is a path literal such as ./disko.nix.
	Path string
	// Raw is verbatim Nix code.
	Raw string
	// List is a Nix list.
	List []Expr
	// With is `with Scope; Body`.
	With struct {
		Scope string
		Body  Expr
	}
	// Attrs is an attribute set.
	Attrs struct {
		Rec      bool
		Bindings []Binding
	}
	// Call applies Fn to Args.
	Call struct {
		Fn   string
		Args []Expr
	}
	// Lambda is a function. With Args set it takes an attribute set pattern,
	// otherwise a single identifier Arg.
	Lambda struct {
		Arg      string
		Args     []string
		Ellipsis bool
		At       string // {…}@At
		Body     Expr
	}
	// Let is `let … in Body`.
	Let struct {
		Bindings []Binding
		Body     Expr
	}
)

// Binding is one `path = value;` or `inherit …;` entry.
type Binding struct {
	Path    []string
	Value   Expr
	Inherit []string // when set, Path and Value are ignored
	From    string   // inherit (From) …
	Comment string   // printed above the binding, one # line per line
	Gap     bool     // blank line before this binding
}

func (Null) isExpr()   {}
func (Bool) isExpr()   {}
func (Int) isExpr()    {}
func (Float) isExpr()  {}
func (Str) isExpr()    {}
func (Path) isExpr()   {}
func (Raw) isExpr()    {}
func (List) isExpr()   {}
func (With) isExpr()   {}
func (Attrs) isExpr()  {}
func (Call) isExpr()   {}
func (Lambda) isExpr() {}
func (Let) isExpr()    {}

// Bind is shorthand for a binding with a dotted, already-split path.
func Bind(value Expr, path ...string) Binding { return Binding{Path: path, Value: value} }

// Inherit is shorthand for `inherit names…;`.
func Inherit(names ...string) Binding { return Binding{Inherit: names} }

// Set builds an attribute set from bindings.
func Set(b ...Binding) Attrs { return Attrs{Bindings: b} }

// Strings converts Go strings to a list of Nix strings.
func Strings(ss []string) List {
	l := make(List, len(ss))
	for i, s := range ss {
		l[i] = Str(s)
	}
	return l
}

const maxWidth = 100

// Print renders e as a complete file, including the trailing newline.
func Print(e Expr) string {
	return strings.TrimRight(top(e, 0), "\n") + "\n"
}

// Inline renders e at column zero without a trailing newline. It may still
// span lines when the expression does not fit on one.
func Inline(e Expr) string { return value(e, 0, 0) }

func pad(n int) string { return strings.Repeat(" ", n) }

// top renders expressions that start on a fresh line: file bodies, lambda
// bodies and let bodies.
func top(e Expr, ind int) string {
	switch e := e.(type) {
	case Lambda:
		return lambdaHead(e, ind) + "\n" + pad(ind) + top(e.Body, ind)
	case Let:
		var b strings.Builder
		b.WriteString("let\n")
		writeBindings(&b, e.Bindings, ind+2)
		b.WriteString(pad(ind) + "in\n" + pad(ind) + top(e.Body, ind))
		return b.String()
	case Attrs:
		return attrsBlock(e, ind)
	}
	return value(e, ind, ind)
}

func lambdaHead(l Lambda, ind int) string {
	if l.Args == nil && !l.Ellipsis {
		return l.Arg + ":"
	}
	at := ""
	if l.At != "" {
		at = "@" + l.At
	}
	n := len(l.Args)
	if n == 0 {
		return "{ ... }" + at + ":"
	}
	if n == 1 {
		if l.Ellipsis {
			return "{ " + l.Args[0] + ", ... }" + at + ":"
		}
		return "{ " + l.Args[0] + " }" + at + ":"
	}
	var b strings.Builder
	b.WriteString("{\n")
	for _, a := range l.Args {
		b.WriteString(pad(ind+2) + a + ",\n")
	}
	if l.Ellipsis {
		b.WriteString(pad(ind+2) + "...\n")
	}
	b.WriteString(pad(ind) + "}" + at + ":")
	return b.String()
}

// value renders e as the right-hand side of a binding. ind is the indentation
// of the line the value starts on; col is the column it starts at.
func value(e Expr, ind, col int) string {
	switch e := e.(type) {
	case List:
		return list(e, ind, col)
	case With:
		head := "with " + e.Scope + "; "
		return head + value(e.Body, ind, col+len(head))
	case Attrs:
		if s, ok := inheritOnly(e); ok && col+len(s) <= maxWidth {
			return s
		}
		return attrsBlock(e, ind)
	case Call:
		return call(e, ind, col)
	case Str:
		return str(string(e), ind)
	case Raw:
		return raw(string(e), ind)
	case Lambda, Let:
		return "\n" + pad(ind+2) + top(e, ind+2)
	}
	s, _ := oneLine(e)
	return s
}

func inheritOnly(a Attrs) (string, bool) {
	if a.Rec || len(a.Bindings) != 1 || a.Bindings[0].Inherit == nil || a.Bindings[0].Comment != "" {
		return "", false
	}
	return "{ " + bindingInline(a.Bindings[0]) + " }", true
}

func attrsBlock(a Attrs, ind int) string {
	head := "{"
	if a.Rec {
		head = "rec {"
	}
	if len(a.Bindings) == 0 {
		return head + " }"
	}
	var b strings.Builder
	b.WriteString(head + "\n")
	writeBindings(&b, a.Bindings, ind+2)
	b.WriteString(pad(ind) + "}")
	return b.String()
}

func writeBindings(b *strings.Builder, bs []Binding, ind int) {
	for i, x := range bs {
		if x.Gap && i > 0 {
			b.WriteString("\n")
		}
		if x.Comment != "" {
			for _, line := range strings.Split(strings.TrimRight(x.Comment, "\n"), "\n") {
				b.WriteString(strings.TrimRight(pad(ind)+"# "+line, " ") + "\n")
			}
		}
		if x.Inherit != nil {
			b.WriteString(pad(ind) + inherit(x, ind) + "\n")
			continue
		}
		head := AttrPath(x.Path) + " ="
		v := value(x.Value, ind, ind+len(head)+1)
		if strings.HasPrefix(v, "\n") {
			b.WriteString(pad(ind) + head + v + ";\n")
			continue
		}
		// nixfmt moves an over-long call that cannot break after its last
		// argument onto its own line.
		if first, _, multi := strings.Cut(v, "\n"); !multi && ind+len(head)+1+len(first)+1 > maxWidth {
			switch x.Value.(type) {
			case Call, Raw:
				b.WriteString(pad(ind) + head + "\n" + pad(ind+2) + value(x.Value, ind+2, ind+2) + ";\n")
				continue
			}
		}
		b.WriteString(pad(ind) + head + " " + v + ";\n")
	}
}

func inherit(x Binding, ind int) string {
	s := bindingInline(x)
	if ind+len(s) <= maxWidth {
		return s
	}
	var b strings.Builder
	b.WriteString("inherit")
	if x.From != "" {
		b.WriteString(" (" + x.From + ")")
	}
	b.WriteString("\n")
	for _, n := range x.Inherit {
		b.WriteString(pad(ind+2) + AttrName(n) + "\n")
	}
	b.WriteString(pad(ind+2) + ";")
	return b.String()
}

func bindingInline(x Binding) string {
	if x.Inherit != nil {
		s := "inherit "
		if x.From != "" {
			s += "(" + x.From + ") "
		}
		names := make([]string, len(x.Inherit))
		for i, n := range x.Inherit {
			names[i] = AttrName(n)
		}
		return s + strings.Join(names, " ") + ";"
	}
	v, _ := oneLine(x.Value)
	return AttrPath(x.Path) + " = " + v + ";"
}

func list(l List, ind, col int) string {
	if len(l) == 0 {
		return "[ ]"
	}
	if len(l) == 1 {
		if s, ok := element(l[0]); ok && col+len(s)+5 <= maxWidth {
			return "[ " + s + " ]"
		}
	}
	var b strings.Builder
	b.WriteString("[\n")
	for _, e := range l {
		s, ok := element(e)
		if !ok || ind+2+len(s) > maxWidth {
			s = elementBlock(e, ind+2)
		}
		b.WriteString(pad(ind+2) + s + "\n")
	}
	b.WriteString(pad(ind) + "]")
	return b.String()
}

// element renders a list element or function argument on one line.
func element(e Expr) (string, bool) {
	switch e := e.(type) {
	case List:
		if len(e) > 1 {
			return "", false
		}
	case Attrs:
		if len(e.Bindings) > 1 {
			return "", false
		}
	}
	s, ok := oneLine(e)
	if ok && needsParens(e) {
		s = "(" + s + ")"
	}
	return s, ok
}

func elementBlock(e Expr, ind int) string {
	if !needsParens(e) {
		return value(e, ind, ind)
	}
	switch x := e.(type) {
	case Call:
		// (fn arg {
		//   …
		// })
		return "(" + call(x, ind, ind+1) + ")"
	case Lambda:
		if a, ok := x.Body.(Attrs); ok && x.Args == nil && !x.Ellipsis {
			return "(" + x.Arg + ": " + attrsBlock(a, ind) + ")"
		}
	}
	return "(\n" + pad(ind+2) + top(e, ind+2) + "\n" + pad(ind) + ")"
}

func call(c Call, ind, col int) string {
	for i, a := range c.Args {
		if _, ok := oneLine(a); !ok && i < len(c.Args)-1 {
			return callStacked(c, ind)
		}
	}
	var b strings.Builder
	b.WriteString(c.Fn)
	for i, a := range c.Args {
		b.WriteString(" ")
		last := i == len(c.Args)-1
		if !last {
			s, _ := oneLine(a)
			if needsParens(a) {
				s = "(" + s + ")"
			}
			b.WriteString(s)
			continue
		}
		line := b.String()
		if j := strings.LastIndexByte(line, '\n'); j >= 0 {
			line = line[j+1:]
			col = 0
		}
		if s, ok := element(a); ok && col+len(line)+len(s)+1 <= maxWidth {
			b.WriteString(s)
			continue
		}
		b.WriteString(elementBlock(a, ind))
	}
	return b.String()
}

// callStacked puts every argument on its own line, the layout nixfmt uses when
// an argument other than the last spans lines.
func callStacked(c Call, ind int) string {
	var b strings.Builder
	b.WriteString("\n" + pad(ind+2) + c.Fn)
	for _, a := range c.Args {
		s, ok := element(a)
		if !ok || ind+4+len(s) > maxWidth {
			s = elementBlock(a, ind+4)
		}
		b.WriteString("\n" + pad(ind+4) + s)
	}
	return b.String()
}

func needsParens(e Expr) bool {
	switch e := e.(type) {
	case Call:
		return len(e.Args) > 0
	case Lambda, Let, With:
		return true
	case Int:
		return e < 0
	case Float:
		return e < 0
	case Raw:
		return !IsAtom(string(e))
	}
	return false
}

// oneLine renders e without newlines, or reports false when it cannot.
func oneLine(e Expr) (string, bool) {
	switch e := e.(type) {
	case nil, Null:
		return "null", true
	case Bool:
		return strconv.FormatBool(bool(e)), true
	case Int:
		return strconv.FormatInt(int64(e), 10), true
	case Float:
		return formatFloat(float64(e)), true
	case Str:
		if useIndented(string(e)) {
			return "", false
		}
		return Quote(string(e)), true
	case Path:
		return string(e), true
	case Raw:
		s := strings.TrimSpace(string(e))
		return s, !strings.Contains(s, "\n")
	case List:
		if len(e) == 0 {
			return "[ ]", true
		}
		parts := make([]string, len(e))
		for i, x := range e {
			s, ok := oneLine(x)
			if !ok {
				return "", false
			}
			if needsParens(x) {
				s = "(" + s + ")"
			}
			parts[i] = s
		}
		return "[ " + strings.Join(parts, " ") + " ]", true
	case With:
		s, ok := oneLine(e.Body)
		return "with " + e.Scope + "; " + s, ok
	case Attrs:
		if len(e.Bindings) == 0 {
			return "{ }", true
		}
		var parts []string
		for _, x := range e.Bindings {
			if x.Comment != "" {
				return "", false
			}
			if x.Inherit == nil {
				// nixfmt always expands a set that is bound inside a set.
				if a, ok := x.Value.(Attrs); ok && len(a.Bindings) > 0 {
					if _, only := inheritOnly(a); !only {
						return "", false
					}
				}
				if l, ok := x.Value.(List); ok && len(l) > 1 {
					return "", false
				}
				if w, ok := x.Value.(With); ok {
					if l, ok := w.Body.(List); ok && len(l) > 1 {
						return "", false
					}
				}
				if _, ok := oneLine(x.Value); !ok {
					return "", false
				}
			}
			parts = append(parts, bindingInline(x))
		}
		head := "{ "
		if e.Rec {
			head = "rec { "
		}
		return head + strings.Join(parts, " ") + " }", true
	case Call:
		var b strings.Builder
		b.WriteString(e.Fn)
		for i, a := range e.Args {
			var s string
			var ok bool
			if i == len(e.Args)-1 {
				s, ok = element(a)
			} else if s, ok = oneLine(a); ok && needsParens(a) {
				s = "(" + s + ")"
			}
			if !ok {
				return "", false
			}
			b.WriteString(" " + s)
		}
		return b.String(), true
	case Lambda:
		if e.Args != nil || e.Ellipsis {
			return "", false
		}
		if _, ok := e.Body.(Attrs); ok {
			return "", false
		}
		s, ok := oneLine(e.Body)
		return e.Arg + ": " + s, ok
	}
	return "", false
}

func formatFloat(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// raw re-indents verbatim code so it lines up with its surroundings.
func raw(s string, ind int) string {
	s = strings.Trim(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "\n") {
		return s
	}
	lines := strings.Split(s, "\n")
	frozen := quotedContinuation(s)
	// The first line has already lost its indentation, so measure the rest.
	least := -1
	for i, l := range lines[1:] {
		if strings.TrimSpace(l) == "" || frozen[i+1] {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " "))
		if least < 0 || n < least {
			least = n
		}
	}
	if least < 0 {
		least = 0
	}
	for i, l := range lines {
		switch {
		case i == 0 || frozen[i]:
		case strings.TrimSpace(l) == "":
			lines[i] = ""
		default:
			lines[i] = pad(ind) + l[least:]
		}
	}
	return strings.Join(lines, "\n")
}

// quotedContinuation reports which lines begin inside a "…" string. Their
// leading whitespace is significant and must not be touched.
func quotedContinuation(s string) []bool {
	frozen := make([]bool, strings.Count(s, "\n")+1)
	toks, err := Lex(s)
	if err != nil {
		return frozen
	}
	for _, t := range toks {
		if t.Kind != TokString {
			continue
		}
		start := strings.Count(s[:t.Pos], "\n")
		for i := 1; i <= strings.Count(t.Text, "\n"); i++ {
			frozen[start+i] = true
		}
	}
	return frozen
}
