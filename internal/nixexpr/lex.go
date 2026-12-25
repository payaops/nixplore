package nixexpr

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// TokKind classifies a token.
type TokKind int

const (
	TokIdent TokKind = iota
	TokKeyword
	TokNumber
	TokString   // "…" including interpolations
	TokIndented // ''…'' including interpolations
	TokPath     // ./a, ~/a, <nixpkgs> and URIs
	TokOp       // punctuation and operators
	TokComment
)

// Token is a lexical element of Nix source.
type Token struct {
	Kind TokKind
	Text string
	Pos  int // byte offset
}

// Lex splits src into tokens. Strings are returned whole; nested
// interpolations are validated but not returned separately.
func Lex(src string) ([]Token, error) {
	l := &lexer{src: src}
	for l.pos < len(l.src) {
		if err := l.next(); err != nil {
			return nil, err
		}
	}
	return l.toks, nil
}

type lexer struct {
	src  string
	pos  int
	toks []Token
}

func (l *lexer) errf(pos int, format string, args ...any) error {
	line := 1 + strings.Count(l.src[:pos], "\n")
	return fmt.Errorf("line %d: %s", line, fmt.Sprintf(format, args...))
}

func (l *lexer) emit(k TokKind, start int) {
	l.toks = append(l.toks, Token{k, l.src[start:l.pos], start})
}

func identStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func identPart(c byte) bool {
	return identStart(c) || c >= '0' && c <= '9' || c == '-' || c == '\''
}

func pathChar(c byte) bool {
	return identStart(c) || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '+' || c == '/'
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

func (l *lexer) next() error {
	s, start := l.src, l.pos
	c := s[start]
	rest := s[start:]
	switch {
	case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		l.pos++
		return nil
	case c == '#':
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			l.pos += i
		} else {
			l.pos = len(s)
		}
		l.emit(TokComment, start)
		return nil
	case strings.HasPrefix(rest, "/*"):
		i := strings.Index(rest[2:], "*/")
		if i < 0 {
			return l.errf(start, "unterminated comment")
		}
		l.pos += i + 4
		l.emit(TokComment, start)
		return nil
	case c == '"':
		if err := l.quoted(); err != nil {
			return err
		}
		l.emit(TokString, start)
		return nil
	case strings.HasPrefix(rest, "''"):
		if err := l.indented(); err != nil {
			return err
		}
		l.emit(TokIndented, start)
		return nil
	case c == '<':
		if i := strings.IndexByte(rest, '>'); i > 1 && strings.Trim(rest[1:i], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-+/") == "" {
			l.pos += i + 1
			l.emit(TokPath, start)
			return nil
		}
	case strings.HasPrefix(rest, "./") || strings.HasPrefix(rest, "../") || strings.HasPrefix(rest, "~/"),
		c == '/' && len(rest) > 1 && pathChar(rest[1]) && rest[1] != '/':
		l.pos++
		for l.pos < len(s) {
			if pathChar(s[l.pos]) {
				l.pos++
			} else if strings.HasPrefix(s[l.pos:], "${") {
				if err := l.interpolation(); err != nil {
					return err
				}
			} else {
				break
			}
		}
		l.emit(TokPath, start)
		return nil
	case identStart(c):
		for l.pos < len(s) && identPart(s[l.pos]) {
			l.pos++
		}
		// scheme:rest is a (deprecated) URI literal, x: is a lambda
		if l.pos+1 < len(s) && s[l.pos] == ':' && !strings.ContainsRune(" \t\r\n{([\"", rune(s[l.pos+1])) &&
			(identPart(s[l.pos+1]) || s[l.pos+1] == '/') {
			for l.pos < len(s) && (pathChar(s[l.pos]) || strings.IndexByte(":%?&=@~*$,!", s[l.pos]) >= 0) {
				l.pos++
			}
			l.emit(TokPath, start)
			return nil
		}
		// foo/bar is a path literal
		if l.pos+1 < len(s) && s[l.pos] == '/' && pathChar(s[l.pos+1]) && s[l.pos+1] != '/' {
			for l.pos < len(s) && pathChar(s[l.pos]) {
				l.pos++
			}
			l.emit(TokPath, start)
			return nil
		}
		k := TokIdent
		if keywords[s[start:l.pos]] {
			k = TokKeyword
		}
		l.emit(k, start)
		return nil
	case digit(c):
		for l.pos < len(s) && digit(s[l.pos]) {
			l.pos++
		}
		if l.pos+1 < len(s) && s[l.pos] == '.' && digit(s[l.pos+1]) {
			l.pos++
			for l.pos < len(s) && digit(s[l.pos]) {
				l.pos++
			}
		}
		if l.pos < len(s) && (s[l.pos] == 'e' || s[l.pos] == 'E') {
			p := l.pos + 1
			if p < len(s) && (s[p] == '-' || s[p] == '+') {
				p++
			}
			if p < len(s) && digit(s[p]) {
				for p < len(s) && digit(s[p]) {
					p++
				}
				l.pos = p
			}
		}
		l.emit(TokNumber, start)
		return nil
	}
	for _, op := range []string{"...", "${", "==", "!=", "<=", ">=", "&&", "||", "->", "//", "++", "|>", "<|"} {
		if strings.HasPrefix(rest, op) {
			l.pos += len(op)
			l.emit(TokOp, start)
			return nil
		}
	}
	if strings.IndexByte("{}[]()=;:,.@?+-*/<>!", c) >= 0 {
		l.pos++
		l.emit(TokOp, start)
		return nil
	}
	return l.errf(start, "unexpected character %q", string(rune(c)))
}

func (l *lexer) quoted() error {
	start := l.pos
	l.pos++
	for l.pos < len(l.src) {
		switch c := l.src[l.pos]; {
		case c == '\\':
			l.pos += 2
		case c == '"':
			l.pos++
			return nil
		case strings.HasPrefix(l.src[l.pos:], "$${"):
			l.pos += 3
		case strings.HasPrefix(l.src[l.pos:], "${"):
			if err := l.interpolation(); err != nil {
				return err
			}
		default:
			l.pos++
		}
	}
	l.pos = len(l.src)
	return l.errf(start, "unterminated string")
}

func (l *lexer) indented() error {
	start := l.pos
	l.pos += 2
	for l.pos < len(l.src) {
		rest := l.src[l.pos:]
		switch {
		case strings.HasPrefix(rest, "'''"), strings.HasPrefix(rest, "''$"):
			l.pos += 3
		case strings.HasPrefix(rest, `''\`):
			l.pos += 4
		case strings.HasPrefix(rest, "''"):
			l.pos += 2
			return nil
		case strings.HasPrefix(rest, "$${"):
			l.pos += 3
		case strings.HasPrefix(rest, "${"):
			if err := l.interpolation(); err != nil {
				return err
			}
		default:
			l.pos++
		}
	}
	l.pos = len(l.src)
	return l.errf(start, "unterminated '' string")
}

// interpolation consumes ${…}, leaving pos after the closing brace.
func (l *lexer) interpolation() error {
	start := l.pos
	l.pos += 2
	keep := l.toks
	depth := 1
	for l.pos < len(l.src) {
		l.toks = nil
		if err := l.next(); err != nil {
			return err
		}
		if len(l.toks) == 1 && l.toks[0].Kind == TokOp {
			switch l.toks[0].Text {
			case "{", "${":
				depth++
			case "}":
				if depth--; depth == 0 {
					l.toks = keep
					return nil
				}
			}
		}
	}
	return l.errf(start, "unterminated ${ interpolation")
}

var closer = map[string]string{"(": ")", "[": "]", "{": "}", "${": "}"}

// CheckExpr verifies that src is plausibly one complete Nix expression: it
// lexes, its brackets balance and it cannot escape the place it is inserted
// into. It is a fast structural check; nix-instantiate has the final word.
func CheckExpr(src string) error { return check(src, false) }

func check(src string, file bool) error {
	toks, err := Lex(src)
	if err != nil {
		return err
	}
	l := &lexer{src: src}
	type frame struct {
		close string
		// open has the words that wait for something, in their order: "let" for
		// its `in`, "with" and "assert" for their semicolon.
		open []string
	}
	stack := []frame{{}}
	n := 0
	afterLet := false
	for _, t := range toks {
		if t.Kind == TokComment {
			// A trailing comment would swallow the code printed after it.
			if !file && strings.HasPrefix(t.Text, "#") && t.Pos+len(t.Text) == len(strings.TrimRight(src, " \t\n")) {
				return l.errf(t.Pos, "an expression cannot end with a comment")
			}
			continue
		}
		n++
		top := &stack[len(stack)-1]
		let := slices.Contains(top.open, "let")
		if afterLet && t.Kind == TokOp && t.Text == "{" { // let { … } is an old form without `in`
			top.open = top.open[:len(top.open)-1]
		}
		afterLet = t.Kind == TokKeyword && t.Text == "let"
		switch {
		case afterLet:
			top.open = append(top.open, "let")
		case t.Kind == TokKeyword && t.Text == "in":
			if !let {
				return l.errf(t.Pos, "`in` without `let`")
			}
			for top.open[len(top.open)-1] != "let" { // a missing semicolon, see Incomplete
				top.open = top.open[:len(top.open)-1]
			}
			top.open = top.open[:len(top.open)-1]
		case t.Kind == TokKeyword && (t.Text == "with" || t.Text == "assert"):
			top.open = append(top.open, t.Text)
		case t.Kind != TokOp:
		case closer[t.Text] != "":
			stack = append(stack, frame{close: closer[t.Text]})
		case t.Text == ")" || t.Text == "]" || t.Text == "}":
			if top.close != t.Text {
				return l.errf(t.Pos, "unexpected %q", t.Text)
			}
			stack = stack[:len(stack)-1]
		case t.Text == ";":
			if n := len(top.open); n > 0 && top.open[n-1] != "let" {
				top.open = top.open[:n-1]
			} else if n == 0 && top.close != "}" {
				return l.errf(t.Pos, "unexpected %q", ";")
			}
		case t.Text == "=":
			if !let && top.close != "}" {
				return l.errf(t.Pos, "unexpected %q; to compare values use ==", "=")
			}
		}
	}
	if len(stack) > 1 {
		return fmt.Errorf("missing closing %q", stack[len(stack)-1].close)
	}
	if slices.Contains(stack[0].open, "let") {
		return fmt.Errorf("`let` without `in`")
	}
	if n == 0 {
		return fmt.Errorf("empty expression")
	}
	return nil
}

// CheckFile finds mistakes in the text of a whole file, which may end with a
// comment.
func CheckFile(src string) error {
	if err := check(src, true); err != nil {
		return err
	}
	return Incomplete(src)
}

// valueAfter has the tokens that a value has to follow, and valueEnd the ones
// that no value starts with.
var (
	valueAfter = words("= == != < > <= >= && || -> // ++ + - * / ! : |> <| if then else assert with in")
	valueEnd   = words("; ) ] } , = in then else")
)

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// Incomplete finds values and semicolons that are missing in code that passed
// CheckExpr. Such code is harmless, but Nix does not accept it. It belongs to
// what people enter: flakes that have such code already must still open.
func Incomplete(src string) error {
	all, err := Lex(src)
	if err != nil {
		return err
	}
	l := &lexer{src: src}
	toks := slices.DeleteFunc(all, func(t Token) bool { return t.Kind == TokComment })
	// open has what is not finished yet between two brackets: "let" waits for
	// `in`, and "=", "inherit", "with" and "assert" for a semicolon.
	stack := [][]string{nil}
	before := "" // the last token, when a value has to follow it
	for i, t := range toks {
		word := ""
		if t.Kind == TokOp || t.Kind == TokKeyword {
			word = t.Text
		}
		if before != "" && valueEnd[word] {
			return l.errf(toks[i-1].Pos, "a value is missing after %q", before)
		}
		if before = ""; valueAfter[word] {
			before = word
		}
		open, last := &stack[len(stack)-1], ""
		if n := len(*open); n > 0 {
			last = (*open)[n-1]
		}
		missing := func() error { return l.errf(toks[max(0, i-1)].Pos, "a semicolon is missing at the end") }
		switch word {
		case "let":
			if i+1 == len(toks) || toks[i+1].Text != "{" { // let { … } is an old form without `in`
				*open = append(*open, word)
			}
		case "with", "assert", "inherit":
			*open = append(*open, word)
		case "=":
			if last != "" && last != "let" {
				return missing()
			}
			*open = append(*open, word)
		case "in", ";":
			if last == "" || word == ";" && last == "let" {
				return l.errf(t.Pos, "unexpected %q", word)
			}
			if word == "in" && last != "let" {
				return missing()
			}
			*open = (*open)[:len(*open)-1]
		case "(", "[", "{", "${":
			stack = append(stack, nil)
		case ")", "]", "}":
			if last == "let" {
				return l.errf(t.Pos, "`let` without `in`")
			}
			if last != "" {
				return missing()
			}
			if stack = stack[:len(stack)-1]; len(stack) == 0 {
				return l.errf(t.Pos, "unexpected %q", word)
			}
		}
	}
	end := 0
	if len(toks) > 0 {
		end = toks[len(toks)-1].Pos
	}
	if before != "" {
		return l.errf(end, "a value is missing after %q", before)
	}
	if len(stack[0]) > 0 {
		return l.errf(end, "a semicolon is missing at the end")
	}
	return nil
}

// IsAtom reports whether src can stand as a list element or function argument
// without parentheses.
func IsAtom(src string) bool {
	toks, err := Lex(src)
	if err != nil || len(toks) == 0 {
		return false
	}
	i := 0
	group := func() bool {
		depth := 0
		for ; i < len(toks); i++ {
			if toks[i].Kind != TokOp {
				continue
			}
			switch toks[i].Text {
			case "(", "[", "{", "${":
				depth++
			case ")", "]", "}":
				if depth--; depth == 0 {
					i++
					return true
				}
			}
		}
		return false
	}
	switch t := toks[0]; {
	case t.Kind == TokKeyword && t.Text == "rec" && len(toks) > 1 && toks[1].Text == "{":
		i = 1
		if !group() {
			return false
		}
	case t.Kind == TokOp && (t.Text == "(" || t.Text == "[" || t.Text == "{"):
		if !group() {
			return false
		}
	case t.Kind == TokIdent, t.Kind == TokString, t.Kind == TokIndented, t.Kind == TokNumber, t.Kind == TokPath:
		i = 1
	default:
		return false
	}
	for i < len(toks) {
		if toks[i].Text != "." || i+1 >= len(toks) {
			return false
		}
		i++
		switch t := toks[i]; {
		case t.Kind == TokIdent, t.Kind == TokString, t.Kind == TokKeyword:
			i++
		case t.Text == "${":
			if !group() {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// FreeNames returns which of names are referenced in src as variables, rather
// than as attribute names. It is used to drop unused module arguments.
func FreeNames(src string, names ...string) map[string]bool {
	found := map[string]bool{}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	var scan func(string)
	scan = func(s string) {
		toks, err := Lex(s)
		if err != nil {
			// Be conservative: an extra argument is only a lint warning.
			for _, n := range names {
				if strings.Contains(s, n) {
					found[n] = true
				}
			}
			return
		}
		for i, t := range toks {
			switch t.Kind {
			case TokIdent:
				if !want[t.Text] || i > 0 && toks[i-1].Text == "." {
					continue
				}
				if i+1 < len(toks) && toks[i+1].Text == "=" {
					continue
				}
				if attrPathHead(toks, i) {
					continue
				}
				found[t.Text] = true
			case TokString, TokIndented, TokPath:
				for _, inner := range interpolations(t) {
					scan(inner)
				}
			}
		}
	}
	scan(src)
	return found
}

// attrPathHead reports whether token i starts a dotted path that is being
// assigned to, as in `config.foo = …`.
func attrPathHead(toks []Token, i int) bool {
	if i > 0 && toks[i-1].Text != "{" && toks[i-1].Text != ";" && toks[i-1].Text != "let" && toks[i-1].Kind != TokComment {
		return false
	}
	for j := i + 1; j < len(toks); j++ {
		switch t := toks[j]; {
		case t.Text == ".", t.Kind == TokIdent, t.Kind == TokString:
		case t.Text == "=":
			return true
		default:
			return false
		}
	}
	return false
}

func interpolations(t Token) []string {
	var out []string
	s := t.Text
	for i := 0; i < len(s); {
		rest := s[i:]
		switch {
		case t.Kind == TokString && rest[0] == '\\':
			i += 2
		case t.Kind == TokIndented && (strings.HasPrefix(rest, "''$") || strings.HasPrefix(rest, "'''")):
			i += 3
		case strings.HasPrefix(rest, "$${"):
			i += 3
		case strings.HasPrefix(rest, "${"):
			sub := &lexer{src: s, pos: i}
			if sub.interpolation() != nil {
				return out
			}
			out = append(out, s[i+2:sub.pos-1])
			i = sub.pos
		default:
			i++
		}
	}
	return out
}

// notVariables are keywords and names that Nix always provides.
var notVariables = map[string]bool{
	"if": true, "then": true, "else": true, "assert": true, "with": true, "let": true, "in": true, "rec": true, "inherit": true, "or": true,
	"true": true, "false": true, "null": true, "builtins": true, "import": true, "map": true, "toString": true, "throw": true, "abort": true,
	"baseNameOf": true, "dirOf": true, "removeAttrs": true, "isNull": true, "placeholder": true, "derivation": true, "fetchTarball": true,
	"fetchGit": true, "fetchTree": true, "scopedImport": true,
}

// Variables lists the names that src takes from its surroundings, in order
// of appearance.
func Variables(src string) []string {
	var out []string
	var scan func(src string, bound map[string]bool)
	scan = func(src string, outer map[string]bool) {
		toks, err := Lex(src)
		if err != nil {
			return
		}
		toks = slices.DeleteFunc(toks, func(t Token) bool { return t.Kind == TokComment })
		bound := maps.Clone(outer)
		at := func(i int) string {
			if i < 0 || i >= len(toks) {
				return ""
			}
			return toks[i].Text
		}
		scoped := slices.ContainsFunc(toks, func(t Token) bool { return t.Text == "let" || t.Text == "rec" })
		for i, t := range toks {
			switch {
			case t.Kind == TokIdent && (at(i+1) == ":" || at(i+1) == "@" || at(i-1) == "@"):
				bound[t.Text] = true
			case t.Kind == TokIdent && scoped && attrPathHead(toks, i):
				bound[t.Text] = true
			case t.Text == "}" && (at(i+1) == ":" || at(i+1) == "@"): // { a, b ? 1, ... }:
				for j, depth := i-1, 0; j >= 0 && (at(j) != "{" || depth > 0); j-- {
					switch at(j) {
					case "}", ")", "]":
						depth++
					case "{", "(", "[":
						depth--
					}
					if depth == 0 && toks[j].Kind == TokIdent && (at(j-1) == "{" || at(j-1) == ",") {
						bound[toks[j].Text] = true
					}
				}
			}
		}
		inherited := 0 // 1 after inherit, 2 after inherit (source)
		for i, t := range toks {
			switch {
			case t.Text == "inherit":
				inherited = 1
				if at(i+1) == "(" {
					inherited = 2
				}
			case t.Text == ";":
				inherited = 0
			case t.Text == ")" && inherited == 2:
				inherited = 3
			}
			switch t.Kind {
			case TokIdent:
				if bound[t.Text] || notVariables[t.Text] || at(i-1) == "." || at(i-1) == "?" || inherited == 3 || attrPathHead(toks, i) || at(i+1) == "=" || slices.Contains(out, t.Text) {
					continue
				}
				out = append(out, t.Text)
			case TokString, TokIndented, TokPath:
				for _, inner := range interpolations(t) {
					scan(inner, bound)
				}
			}
		}
	}
	scan(src, map[string]bool{})
	return out
}
