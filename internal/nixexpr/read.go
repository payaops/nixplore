package nixexpr

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// File is the structure of a file with Nix code: arguments, a `let`, and a set
// whose nested sets are taken apart into single assignments.
type File struct {
	Header string   // comment above the code
	Args   []string // names of the arguments, of all functions around the set
	Let    []Assignment
	Set    []Assignment
	Loose  []Loose // comments that belong to no assignment
}

// Assignment is one `path = value;`.
type Assignment struct {
	Path    []string
	Value   Expr // data where possible, otherwise Raw
	Comment string
	Line    int
	Source  string // the value as it was written
}

// Loose is a comment without an assignment.
type Loose struct {
	Line int
	Text string
}

// Unreadable is code whose structure is more than arguments and a set.
type Unreadable struct {
	Line int
	Text string
}

func (e *Unreadable) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Text) }

// reader takes tokens apart. Comments are kept in the list.
type reader struct {
	src   string
	toks  []Token
	first int // number of the first line
	loose []Loose
}

// ReadFile reads a file that passed CheckFile. The error is an *Unreadable when
// the code is fine, but not of the simple form.
func ReadFile(src string) (*File, error) {
	r, err := newReader(src, 1)
	if err != nil {
		return nil, err
	}
	f := &File{}
	i, header := r.comments(0)
	f.Header = header
	for {
		next, args, ok, err := r.head(i)
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		f.Args = append(f.Args, args...)
		i = r.skip(next)
	}
	if r.is(i, "let") && !r.is(r.code(i+1), "{") {
		var end int
		if f.Let, end, err = r.bindings(i+1, "in", nil); err != nil {
			return nil, err
		}
		i = r.skip(end + 1)
	}
	if !r.is(i, "{") {
		if i >= len(r.toks) {
			return nil, &Unreadable{r.first, "there is no code"}
		}
		return nil, &Unreadable{r.line(i), fmt.Sprintf("`%s` stands before the set with the settings", r.toks[i].Text)}
	}
	var end int
	if f.Set, end, err = r.bindings(i+1, "}", nil); err != nil {
		return nil, err
	}
	if rest := r.skip(end + 1); rest < len(r.toks) {
		return nil, &Unreadable{r.line(rest), fmt.Sprintf("`%s` stands after the set with the settings", r.toks[rest].Text)}
	}
	f.Loose = r.loose
	return f, nil
}

// ReadSet reads code that is nothing but a set. line is where it starts.
func ReadSet(src string, line int) (set []Assignment, loose []Loose, err error) {
	r, err := newReader(src, line)
	if err != nil {
		return nil, nil, err
	}
	i := r.skip(0)
	if !r.is(i, "{") {
		return nil, nil, &Unreadable{line, "this is not a set"}
	}
	set, end, err := r.bindings(i+1, "}", nil)
	if err != nil {
		return nil, nil, err
	}
	if rest := r.skip(end + 1); rest < len(r.toks) {
		return nil, nil, &Unreadable{r.line(rest), "there is more than a set"}
	}
	return set, r.loose, nil
}

// Elements takes a list apart: `[ a b ]`, or `with scope; [ a b ]`.
type Elements struct {
	Scope    string
	Items    []Assignment // without a path
	Comments bool         // there are comments between the elements
}

// ReadList reads code that is nothing but a list. line is where it starts.
func ReadList(src string, line int) (*Elements, bool) {
	r, err := newReader(src, line)
	if err != nil {
		return nil, false
	}
	out := &Elements{}
	i := r.code(0)
	if r.is(i, "with") {
		scope := r.code(i + 1)
		if scope >= len(r.toks) || r.toks[scope].Kind != TokIdent || !r.is(r.code(scope+1), ";") {
			return nil, false
		}
		out.Scope = r.toks[scope].Text
		i = r.code(r.code(scope+1) + 1)
	}
	if !r.is(i, "[") {
		return nil, false
	}
	end := r.match(i)
	if end < 0 || r.code(end+1) < len(r.toks) {
		return nil, false
	}
	for _, t := range r.toks {
		out.Comments = out.Comments || t.Kind == TokComment
	}
	spans, ok := r.elements(i+1, end)
	if !ok {
		return nil, false
	}
	for _, s := range spans {
		out.Items = append(out.Items, Assignment{Value: r.value(s[0], s[1]), Source: r.text(s[0], s[1]), Line: r.line(s[0])})
	}
	return out, true
}

func newReader(src string, line int) (*reader, error) {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	toks, err := Lex(src)
	return &reader{src: src, toks: toks, first: line}, err
}

func (r *reader) line(i int) int {
	if i >= len(r.toks) {
		return r.first + strings.Count(r.src, "\n")
	}
	return r.first + strings.Count(r.src[:r.toks[i].Pos], "\n")
}

func (r *reader) endLine(i int) int { return r.line(i) + strings.Count(r.toks[i].Text, "\n") }

// is reports whether token i is this keyword or operator.
func (r *reader) is(i int, text string) bool {
	return i < len(r.toks) && r.toks[i].Text == text && (r.toks[i].Kind == TokOp || r.toks[i].Kind == TokKeyword)
}

// code is the first token from i on that is no comment.
func (r *reader) code(i int) int {
	for i < len(r.toks) && r.toks[i].Kind == TokComment {
		i++
	}
	return i
}

// comments reads the comments from i on.
func (r *reader) comments(i int) (next int, text string) {
	next = r.code(i)
	var parts []string
	for _, t := range r.toks[i:next] {
		parts = append(parts, plainComment(t.Text))
	}
	return next, strings.Join(parts, "\n")
}

// skip is code for places where a comment gets lost.
func (r *reader) skip(i int) int {
	next := r.code(i)
	for ; i < next; i++ {
		r.loose = append(r.loose, Loose{r.line(i), plainComment(r.toks[i].Text)})
	}
	return next
}

func plainComment(s string) string {
	if rest, ok := strings.CutPrefix(s, "/*"); ok {
		lines := strings.Split(strings.TrimSuffix(rest, "*/"), "\n")
		for i, l := range lines {
			l = strings.TrimSpace(l)
			lines[i] = strings.TrimPrefix(strings.TrimPrefix(l, "*"), " ")
		}
		return strings.Trim(strings.Join(lines, "\n"), "\n")
	}
	return strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(s, "#"), " "), " \t\r")
}

// match finds the bracket that closes the one at i, or -1.
func (r *reader) match(i int) int {
	depth := 0
	for ; i < len(r.toks); i++ {
		if r.toks[i].Kind != TokOp {
			continue
		}
		switch r.toks[i].Text {
		case "(", "[", "{", "${":
			depth++
		case ")", "]", "}":
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

// head reads the arguments of a function at i, when there is one.
func (r *reader) head(i int) (next int, args []string, ok bool, err error) {
	if i >= len(r.toks) {
		return i, nil, false, nil
	}
	if r.toks[i].Kind == TokIdent {
		switch after := r.code(i + 1); {
		case r.is(after, ":"):
			return after + 1, []string{r.toks[i].Text}, true, nil
		case r.is(after, "@"):
			next, args, ok, err = r.head(r.code(after + 1))
			return next, append([]string{r.toks[i].Text}, args...), ok, err
		}
		return i, nil, false, nil
	}
	if !r.is(i, "{") {
		return i, nil, false, nil
	}
	end := r.match(i)
	if end < 0 {
		return i, nil, false, nil
	}
	after := r.code(end + 1)
	if r.is(after, "@") {
		name := r.code(after + 1)
		if name >= len(r.toks) {
			return i, nil, false, nil
		}
		args = append(args, r.toks[name].Text)
		after = r.code(name + 1)
	}
	if !r.is(after, ":") {
		return i, nil, false, nil
	}
	for j := i + 1; j < end; j++ {
		switch t := r.toks[j]; {
		case t.Kind == TokComment:
			r.loose = append(r.loose, Loose{r.line(j), plainComment(t.Text)})
		case t.Kind == TokIdent:
			args = append(args, t.Text)
		case t.Text == "?":
			return i, nil, false, &Unreadable{r.line(j), fmt.Sprintf("the argument `%s` has a default value", r.toks[j-1].Text)}
		}
	}
	return after + 1, args, true, nil
}

// bindings reads assignments up to the token that closes them, and returns
// where that is.
func (r *reader) bindings(i int, closing string, prefix []string) (out []Assignment, end int, err error) {
	var pending []Token
	last := -1 // the token that ended the last assignment
	for {
		for ; i < len(r.toks) && r.toks[i].Kind == TokComment; i++ {
			// A comment behind an assignment belongs to that one.
			if last >= 0 && len(out) > 0 && r.line(i) == r.endLine(last) && strings.HasPrefix(r.toks[i].Text, "#") {
				x := &out[len(out)-1]
				x.Comment = joinComments(x.Comment, plainComment(r.toks[i].Text))
				continue
			}
			pending = append(pending, r.toks[i])
		}
		if i >= len(r.toks) {
			return nil, i, fmt.Errorf("missing closing %q", closing)
		}
		if r.is(i, closing) {
			for _, t := range pending {
				r.loose = append(r.loose, Loose{r.first + strings.Count(r.src[:t.Pos], "\n"), plainComment(t.Text)})
			}
			return out, i, nil
		}
		line, comment := r.line(i), ""
		for n, t := range pending {
			if n > 0 {
				comment += "\n"
			}
			comment += plainComment(t.Text)
		}
		pending = nil
		if r.is(i, "inherit") {
			list, end, err := r.inherit(i, prefix)
			if err != nil {
				return nil, i, err
			}
			if len(list) > 0 {
				list[0].Comment = comment
			}
			out, last, i = append(out, list...), end, end+1
			continue
		}
		path, at, err := r.path(i)
		if err != nil {
			return nil, i, err
		}
		path = append(slices.Clone(prefix), path...)
		if !r.is(at, "=") {
			return nil, i, fmt.Errorf("line %d: expected %q", line, "=")
		}
		stop := r.end(at + 1)
		if stop < 0 {
			return nil, i, fmt.Errorf("line %d: a semicolon is missing", line)
		}
		from, before := r.comments(at + 1)
		to := stop
		for to > from && r.toks[to-1].Kind == TokComment {
			to--
		}
		_, after := r.comments(to)
		comment = joinComments(comment, before, after)
		if from >= to {
			return nil, i, fmt.Errorf("line %d: a value is missing", line)
		}
		list := r.assign(path, from, to)
		if len(list) == 0 {
			list = []Assignment{{Path: path, Value: Attrs{}, Line: line, Source: "{ }"}}
		}
		list[0].Comment = joinComments(comment, list[0].Comment)
		out, last, i = append(out, list...), stop, stop+1
	}
}

func joinComments(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n")
}

// assign takes the set from tokens a to b apart. Any other value, and a set
// that is more than data, becomes a single assignment.
func (r *reader) assign(path []string, a, b int) []Assignment {
	if r.is(a, "{") && r.match(a) == b-1 {
		loose := len(r.loose)
		if out, end, err := r.bindings(a+1, "}", path); err == nil && end == b-1 {
			return out
		}
		r.loose = r.loose[:loose]
	}
	x := Assignment{Path: path, Line: r.line(a), Source: r.text(a, b), Value: r.value(a, b)}
	// lib.mkForce and lib.mkDefault have a place in the settings.
	if a+3 < b && r.toks[a].Text == "lib" && r.toks[a+1].Text == "." && (r.toks[a+2].Text == "mkForce" || r.toks[a+2].Text == "mkDefault") {
		if spans, ok := r.elements(a+3, b); ok && len(spans) == 1 {
			x.Value = Call{Fn: "lib." + r.toks[a+2].Text, Args: []Expr{r.value(a+3, b)}}
		}
	}
	return []Assignment{x}
}

// path reads the name of an assignment and returns the token after it.
func (r *reader) path(i int) (path []string, next int, err error) {
	for {
		if i >= len(r.toks) {
			return nil, i, fmt.Errorf("line %d: unexpected end", r.line(i))
		}
		switch t := r.toks[i]; {
		case t.Kind == TokIdent, t.Kind == TokKeyword && t.Text == "or":
			path = append(path, t.Text)
		case t.Kind == TokString:
			s, ok := literal(t)
			if !ok {
				return nil, i, &Unreadable{r.line(i), "the name of a setting is computed"}
			}
			path = append(path, s)
		case t.Text == "${":
			return nil, i, &Unreadable{r.line(i), "the name of a setting is computed"}
		default:
			return nil, i, fmt.Errorf("line %d: unexpected %q", r.line(i), t.Text)
		}
		if i = r.skip(i + 1); !r.is(i, ".") {
			return path, i, nil
		}
		i = r.skip(i + 1)
	}
}

// inherit turns `inherit a;` into a = a and `inherit (x) a;` into a = (x).a.
func (r *reader) inherit(i int, prefix []string) (out []Assignment, end int, err error) {
	from := ""
	i = r.skip(i + 1)
	if r.is(i, "(") {
		stop := r.match(i)
		if stop < 0 {
			return nil, i, fmt.Errorf("line %d: missing closing %q", r.line(i), ")")
		}
		if from = r.text(i, stop+1); IsAtom(r.text(i+1, stop)) {
			from = r.text(i+1, stop)
		}
		from += "."
		i = r.skip(stop + 1)
	}
	for ; !r.is(i, ";"); i = r.skip(i + 1) {
		if i >= len(r.toks) || r.toks[i].Kind == TokOp {
			return nil, i, &Unreadable{r.line(min(i, len(r.toks)-1)), "`inherit` has a computed name"}
		}
		name := r.toks[i].Text
		if s, ok := literal(r.toks[i]); ok {
			name = s
		}
		code := from + AttrName(name)
		out = append(out, Assignment{Path: append(slices.Clone(prefix), name), Value: Raw(code), Line: r.line(i), Source: code})
	}
	return out, i, nil
}

// end finds the semicolon that ends the value from i on, or -1.
func (r *reader) end(i int) int {
	var open []string
	for ; i < len(r.toks); i++ {
		t := r.toks[i]
		if t.Kind != TokOp && t.Kind != TokKeyword {
			continue
		}
		switch t.Text {
		case "(", "[", "{", "${":
			if i = r.match(i); i < 0 {
				return -1
			}
		case ")", "]", "}":
			return -1
		case "let":
			if !r.is(r.code(i+1), "{") {
				open = append(open, "let")
			}
		case "with", "assert":
			open = append(open, t.Text)
		case "in":
			if len(open) == 0 {
				return -1
			}
			open = open[:len(open)-1]
		case ";":
			if len(open) == 0 {
				return i
			}
			if open[len(open)-1] != "let" {
				open = open[:len(open)-1]
			}
		}
	}
	return -1
}

func (r *reader) text(a, b int) string {
	if a >= b {
		return ""
	}
	return r.src[r.toks[a].Pos : r.toks[b-1].Pos+len(r.toks[b-1].Text)]
}

// value reads the expression from tokens a to b as data. What is more than
// data stays code, and so does everything with a comment in it.
func (r *reader) value(a, b int) Expr {
	raw := Raw(r.text(a, b))
	// The place in the file says nothing about the code itself.
	if flat := unindent(string(raw)); flat != string(raw) && sameCode(flat, true) == sameCode(string(raw), true) {
		raw = Raw(flat)
	}
	for _, t := range r.toks[a:b] {
		if t.Kind == TokComment {
			return raw
		}
	}
	if b-a == 1 {
		switch t := r.toks[a]; t.Kind {
		case TokString, TokIndented:
			if s, ok := literal(t); ok {
				return Str(s)
			}
		case TokNumber:
			return numberOf(t.Text)
		case TokIdent:
			switch t.Text {
			case "true", "false":
				return Bool(t.Text == "true")
			case "null":
				return Null{}
			}
		}
		return raw
	}
	if b-a == 2 && r.is(a, "-") && r.toks[a+1].Kind == TokNumber {
		switch n := numberOf(r.toks[a+1].Text).(type) {
		case Int:
			return -n
		case Float:
			return -n
		}
		return raw
	}
	if r.toks[a].Kind != TokOp || r.match(a) != b-1 {
		return raw
	}
	switch r.toks[a].Text {
	case "(":
		return r.value(a+1, b-1)
	case "[":
		spans, ok := r.elements(a+1, b-1)
		if !ok {
			return raw
		}
		l := List{}
		for _, s := range spans {
			l = append(l, r.value(s[0], s[1]))
		}
		return l
	case "{":
		list, end, err := r.bindings(a+1, "}", nil)
		if err != nil || end != b-1 {
			return raw
		}
		set, ok := Nest(list)
		if !ok {
			return raw
		}
		return set
	}
	return raw
}

func unindent(s string) string { return raw(s, 0) }

// Nest puts assignments together to one set. It reports false when they do not
// fit into each other or when they are more than data.
func Nest(list []Assignment) (Attrs, bool) {
	leaves := make([]Leaf, len(list))
	for i, x := range list {
		if _, call := x.Value.(Call); call {
			x.Value = Raw(x.Source)
		}
		leaves[i] = Leaf{Path: x.Path, Value: x.Value}
	}
	set, rest := Merge(leaves)
	return set, len(rest) == 0
}

func numberOf(s string) Expr {
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return Int(i)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && strings.ContainsAny(s, ".eE") {
		return Float(f)
	}
	return Raw(s)
}

// elements finds the elements of a list between tokens a and b.
func (r *reader) elements(a, b int) (out [][2]int, ok bool) {
	for i := r.code(a); i < b; i = r.code(i) {
		start := i
		switch t := r.toks[i]; {
		case r.is(i, "rec") && r.is(r.code(i+1), "{"):
			i = r.match(r.code(i+1)) + 1
		case r.is(i, "("), r.is(i, "["), r.is(i, "{"):
			i = r.match(i) + 1
		case t.Kind == TokOp, t.Kind == TokKeyword:
			return nil, false
		default:
			i++
		}
		for r.is(r.code(i), ".") {
			if i = r.code(r.code(i) + 1); i >= b {
				return nil, false
			}
			if r.is(i, "${") {
				i = r.match(i)
			}
			i++
		}
		if r.is(r.code(i), "or") {
			return nil, false
		}
		if i <= start || i > b {
			return nil, false
		}
		out = append(out, [2]int{start, i})
	}
	return out, true
}

// part is a piece of a string: text, or the code of an interpolation.
type part struct {
	text string
	code bool
}

// literal is the text of a string without interpolations.
func literal(t Token) (string, bool) {
	if t.Kind != TokString && t.Kind != TokIndented {
		return "", false
	}
	switch ps := stringParts(t); {
	case len(ps) == 0:
		return "", true
	case len(ps) == 1 && !ps[0].code:
		return ps[0].text, true
	}
	return "", false
}

// stringParts evaluates a string token like Nix does, up to interpolations.
func stringParts(t Token) []part {
	indented := t.Kind == TokIndented
	s := t.Text[1 : len(t.Text)-1]
	if indented {
		s = t.Text[2 : len(t.Text)-2]
		if first, rest, ok := strings.Cut(s, "\n"); ok && strings.Trim(first, " ") == "" {
			s = rest
		}
	}
	// piece is a character of the source, or something that Nix does not count
	// as indentation: an escape or an interpolation.
	type piece struct {
		text        string
		solid, code bool
	}
	var pieces []piece
	for i := 0; i < len(s); {
		rest := s[i:]
		switch {
		case strings.HasPrefix(rest, "$${"):
			pieces, i = append(pieces, piece{text: "$${", solid: true}), i+3
		case strings.HasPrefix(rest, "${"):
			sub := &lexer{src: s, pos: i}
			if sub.interpolation() != nil {
				sub.pos = len(s)
			}
			pieces, i = append(pieces, piece{text: strings.TrimSuffix(s[i+2:sub.pos], "}"), solid: true, code: true}), sub.pos
		case !indented && rest[0] == '\\' && len(rest) > 1:
			pieces, i = append(pieces, piece{text: string([]byte{unescape(rest[1])}), solid: true}), i+2
		case indented && strings.HasPrefix(rest, "'''"):
			pieces, i = append(pieces, piece{text: "''", solid: true}), i+3
		case indented && strings.HasPrefix(rest, "''$"):
			pieces, i = append(pieces, piece{text: "$", solid: true}), i+3
		case indented && strings.HasPrefix(rest, `''\`) && len(rest) > 3:
			pieces, i = append(pieces, piece{text: string([]byte{unescape(rest[3])}), solid: true}), i+4
		default:
			pieces, i = append(pieces, piece{text: rest[:1]}), i+1
		}
	}
	if indented {
		least, now, start := -1, 0, true
		for _, p := range pieces {
			switch {
			case !p.solid && p.text == "\n":
				start, now = true, 0
			case !start:
			case !p.solid && p.text == " ":
				now++
			default:
				if start = false; least < 0 || now < least {
					least = now
				}
			}
		}
		var out []piece
		now, start = 0, true
		for _, p := range pieces {
			if start && !p.solid && p.text == " " {
				if now++; least < 0 || now <= least {
					continue
				}
			} else {
				start = !p.solid && p.text == "\n"
				if start {
					now = 0
				}
			}
			out = append(out, p)
		}
		// The last line does not count when it is empty.
		end := len(out)
		for end > 0 && !out[end-1].solid && out[end-1].text == " " {
			end--
		}
		if end > 0 && !out[end-1].solid && out[end-1].text == "\n" {
			out = out[:end]
		}
		pieces = out
	}
	var out []part
	for _, p := range pieces {
		if n := len(out); n > 0 && !p.code && !out[n-1].code {
			out[n-1].text += p.text
		} else {
			out = append(out, part{p.text, p.code})
		}
	}
	return out
}

// Same writes an expression in a form that does not depend on layout: two
// expressions with the same form mean the same. Comments inside of code are
// part of it only when they are asked for.
func Same(e Expr, comments bool) string {
	switch e := e.(type) {
	case Str:
		return strconv.Quote(string(e))
	case Raw:
		return sameCode(string(e), comments)
	case Path:
		return sameCode(string(e), comments)
	case List:
		parts := make([]string, len(e))
		for i, x := range e {
			parts[i] = Same(x, comments)
		}
		return "[" + strings.Join(parts, " ") + "]"
	case Attrs:
		var parts []string
		var walk func(prefix []string, a Attrs)
		walk = func(prefix []string, a Attrs) {
			for _, b := range a.Bindings {
				path := append(slices.Clone(prefix), b.Path...)
				if b.Inherit != nil {
					parts = append(parts, bindingInline(b))
				} else if in, ok := b.Value.(Attrs); ok && !in.Rec && len(in.Bindings) > 0 {
					walk(path, in)
				} else {
					parts = append(parts, AttrPath(path)+"="+Same(b.Value, comments)+";")
				}
			}
		}
		walk(nil, e)
		slices.Sort(parts)
		return "{" + strings.Join(parts, "") + "}"
	case Call:
		s := e.Fn
		for _, a := range e.Args {
			s += " (" + Same(a, comments) + ")"
		}
		return s
	}
	s, _ := oneLine(e)
	return s
}

func sameCode(src string, comments bool) string {
	var b strings.Builder
	for _, s := range sameTokens(src, comments) {
		b.WriteString(s.text + " ")
	}
	return b.String()
}

type sameToken struct {
	text string
	pos  int
}

func sameTokens(src string, comments bool) []sameToken {
	toks, err := Lex(src)
	if err != nil {
		return []sameToken{{src, 0}}
	}
	var out []sameToken
	for _, t := range toks {
		text := t.Text
		switch t.Kind {
		case TokComment:
			if !comments {
				continue
			}
			text = "#" + plainComment(t.Text) + "\n"
		case TokString, TokIndented:
			text = ""
			for _, p := range stringParts(t) {
				if p.code {
					text += "${" + sameCode(p.text, comments) + "}"
				} else {
					text += strconv.Quote(p.text)
				}
			}
			if text == "" {
				text = `""`
			}
		}
		out = append(out, sameToken{text, t.Pos})
	}
	return out
}

// Differs returns how many lines into a the first difference to b is.
func Differs(a, b string) int {
	x, y := sameTokens(a, false), sameTokens(b, false)
	for i := range x {
		if i >= len(y) || x[i].text != y[i].text {
			return strings.Count(a[:x[i].pos], "\n")
		}
	}
	return strings.Count(a, "\n")
}

// ToJSON is the opposite of ParseJSON. It reports false for a set that JSON
// cannot hold.
func ToJSON(e Expr) (json.RawMessage, bool) {
	marshal := func(v any) (json.RawMessage, bool) {
		b, err := json.Marshal(v)
		return b, err == nil
	}
	switch e := e.(type) {
	case Null:
		return json.RawMessage("null"), true
	case Float:
		return json.RawMessage(formatFloat(float64(e))), true
	case Bool, Int, Str:
		return marshal(e)
	case Raw:
		return marshal(map[string]string{RawKey: string(e)})
	case Call:
		return marshal(map[string]string{RawKey: Code(e)})
	case List:
		out := make([]json.RawMessage, len(e))
		for i, x := range e {
			var ok bool
			if out[i], ok = ToJSON(x); !ok {
				return nil, false
			}
		}
		return marshal(out)
	case Attrs:
		tree := map[string]any{}
		if e.Rec || !fill(tree, e) {
			return nil, false
		}
		return marshal(tree)
	}
	return nil, false
}

func fill(tree map[string]any, a Attrs) bool {
	for _, b := range a.Bindings {
		if b.Inherit != nil || a.Rec || slices.Contains(b.Path, RawKey) {
			return false
		}
		at := tree
		for _, p := range b.Path[:len(b.Path)-1] {
			in, ok := at[p].(map[string]any)
			if !ok {
				if at[p] != nil {
					return false
				}
				in = map[string]any{}
				at[p] = in
			}
			at = in
		}
		last := b.Path[len(b.Path)-1]
		if at[last] != nil {
			return false
		}
		if in, ok := b.Value.(Attrs); ok {
			set := map[string]any{}
			if !fill(set, in) {
				return false
			}
			at[last] = set
			continue
		}
		v, ok := ToJSON(b.Value)
		if !ok {
			return false
		}
		at[last] = v
	}
	return true
}
