package catalog

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"modernc.org/sqlite"

	"nixplore/internal/strict"
)

// ErrQuery is returned for a search that asks for too much.
var ErrQuery = errors.New("a search can have at most 24 parts")

// Operators explains what a search understands besides words.
const Operators = `=name for exactly this name, ^start and end$ for its beginning and end, !word to leave something out, ~name for similar names, "two words" for a phrase, | for or`

// term is a part of a search with an operator.
type term struct {
	op   byte // 0 for a word, or one of = ^ $ ~ " and w for the whole name
	not  bool
	text string
}

// parseQuery reads a search with operators: alternatives of terms that all have
// to match. It returns nothing for a search without operators.
func parseQuery(q string) ([][]term, error) {
	var out [][]term
	var group []term
	special, count := false, 0
	next := func() {
		if len(group) > 0 {
			out = append(out, group)
		}
		group = nil
	}
	named := func(s string) bool {
		r, _ := utf8.DecodeRuneInString(s)
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '"' || r == '_'
	}
	for q = strings.ToLower(q); ; {
		q = strings.TrimLeftFunc(q, unicode.IsSpace)
		if q == "" {
			break
		}
		if q[0] == '|' {
			next()
			special, q = true, q[1:]
			continue
		}
		var t term
		if q[0] == '!' && (named(q[1:]) || len(q) > 2 && strings.IndexByte("=^~", q[1]) >= 0 && named(q[2:])) {
			t.not, special, q = true, true, q[1:]
		}
		if strings.IndexByte("=^~", q[0]) >= 0 && named(q[1:]) {
			t.op, special, q = q[0], true, q[1:]
		}
		if q[0] == '"' {
			t.text, q, _ = strings.Cut(q[1:], `"`)
			if t.op == 0 {
				t.op = '"'
			}
			special = special || t.text != ""
		} else {
			end := strings.IndexFunc(q, func(r rune) bool { return unicode.IsSpace(r) || r == '|' })
			if end < 0 {
				end = len(q)
			}
			t.text, q = q[:end], q[end:]
		}
		if t.op != '~' && len(t.text) > 1 && strings.HasSuffix(t.text, "$") || t.op == '"' && strings.HasPrefix(q, "$") {
			q = strings.TrimPrefix(q, "$")
			t.text, special = strings.TrimSuffix(t.text, "$"), true
			switch t.op {
			case '^', '=':
				t.op = 'w'
			default:
				t.op = '$'
			}
		}
		if t.text = strings.TrimSpace(t.text); t.text == "" || (t.op == 0 || t.op == '"') && len(words(t.text)) == 0 {
			continue
		}
		if count++; count > 24 {
			return nil, ErrQuery
		}
		group = append(group, t)
	}
	next()
	if !special {
		return nil, nil
	}
	return out, nil
}

// scope says where a search looks.
type scope struct {
	fts, id string
	names   []string // columns
	path    bool     // the name is the path of an option
}

var (
	inPackages = scope{"packages_fts", "p.id", []string{"p.attr", "p.name", "p.program"}, false}
	inOptions  = scope{"options_fts", "o.id", []string{"o.path"}, true}
)

func (s scope) like(patterns ...string) (string, []any) {
	var or []string
	var args []any
	for _, c := range s.names {
		for _, p := range patterns {
			or, args = append(or, c+` LIKE ? ESCAPE '\'`), append(args, p)
		}
	}
	return strings.Join(or, " OR "), args
}

// fuzzy is the expression for the distance of a name to a word.
func (s scope) fuzzy(word string) (string, []any) {
	return "nixplore_distance(?, " + strings.Join(s.names, ", ") + ")", []any{word}
}

func (s scope) term(t term) (string, []any) {
	x := likeEscape(t.text)
	var where string
	var args []any
	switch t.op {
	case 'w':
		where, args = s.like(x)
	case '=':
		if s.path {
			where, args = s.like(x, x+".%", "%."+x, "%."+x+".%")
		} else {
			where, args = s.like(x, "%."+x)
		}
	case '^':
		where, args = s.like(x + "%")
	case '$':
		where, args = s.like("%" + x)
	case '~':
		where, args = s.fuzzy(t.text)
		where += fmt.Sprintf(" < %d", far)
	default:
		where, args = s.like("%" + x + "%")
		if fts := match(t.text); fts != "" {
			if t.op == '"' {
				fts = `"` + strings.Join(words(t.text), " ") + `"*`
			}
			where, args = where+" OR "+s.id+" IN (SELECT rowid FROM "+s.fts+" WHERE "+s.fts+" MATCH ?)", append(args, fts)
		}
	}
	if t.not {
		return "NOT (" + where + ")", args
	}
	return "(" + where + ")", args
}

// score turns a search with operators into a condition and an order. rank
// tells how well a name fits a word.
func (s scope) search(groups [][]term, rank func(word string) (string, []any)) (where string, whereArgs []any, score string, scoreArgs []any) {
	var or []string
	for _, g := range groups {
		var and []string
		ranked := false
		for _, t := range g {
			w, a := s.term(t)
			and, whereArgs = append(and, w), append(whereArgs, a...)
			if t.not {
				continue
			}
			if t.op == '~' {
				d, a := s.fuzzy(t.text)
				score, scoreArgs = score+" - 200 * "+d, append(scoreArgs, a...)
			}
			if !ranked { // the first word is what it is about
				r, a := rank(t.text)
				score, scoreArgs, ranked = score+" + "+r, append(scoreArgs, a...), true
			}
		}
		or = append(or, "("+strings.Join(and, " AND ")+")")
	}
	return "(" + strings.Join(or, " OR ") + ")", whereArgs, score, scoreArgs
}

// typos looks for the words of a search and for names that are similar.
func (s scope) typos(q string) (where string, whereArgs []any, score string, scoreArgs []any) {
	var and []string
	for i, w := range words(q) {
		if i == 24 {
			break
		}
		c, a := s.term(term{text: w})
		if len(w) > 3 {
			d, b := s.fuzzy(w)
			c, a = fmt.Sprintf("(%s OR %s < %d)", c, d, far), append(a, b...)
			score, scoreArgs = score+" - 200 * "+d, append(scoreArgs, b...)
		}
		and, whereArgs = append(and, c), append(whereArgs, a...)
	}
	return strings.Join(and, " AND "), whereArgs, score, scoreArgs
}

// far is the distance of names that are not similar.
const far = 3

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("nixplore_distance", -1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		word, _ := args[0].(string)
		best := far
		for _, a := range args[1:] {
			name, _ := a.(string)
			if best = min(best, distance(word, strings.ToLower(name))); best == 0 {
				break
			}
		}
		return int64(best), nil
	})
}

// distance counts the typing mistakes between a word and the most similar part
// of a name.
func distance(word, name string) int {
	if strings.Contains(name, word) {
		return 0
	}
	allowed := 0
	switch n := len(word); {
	case n >= 6:
		allowed = 2
	case n >= 3:
		allowed = 1
	}
	best := far
	try := func(part string) {
		if d := len(part) - len(word); d > allowed || -d > allowed || len(part) < 2 {
			return
		}
		// Hardly anybody gets both of the first two letters wrong.
		if part[0] != word[0] && part[1] != word[1] && part[0] != word[1] && part[1] != word[0] {
			return
		}
		if d := strict.Distance(word, part); d <= allowed {
			best = min(best, d)
		}
	}
	segment, piece := 0, 0
	for i := 0; i <= len(name); i++ {
		end := i == len(name) || name[i] == '.'
		if !end && name[i] != '-' && name[i] != '_' {
			continue
		}
		if piece > segment || !end {
			try(name[piece:i])
		}
		if piece = i + 1; end {
			try(name[segment:i])
			segment = piece
		}
	}
	return best
}
