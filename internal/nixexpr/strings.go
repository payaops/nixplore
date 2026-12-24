package nixexpr

import (
	"fmt"
	"strings"
)

var keywords = map[string]bool{
	"if": true, "then": true, "else": true, "assert": true, "with": true,
	"let": true, "in": true, "rec": true, "inherit": true, "or": true,
}

// IsIdent reports whether s can be written as a bare identifier.
func IsIdent(s string) bool {
	if s == "" || keywords[s] {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '-' || c == '\''):
		default:
			return false
		}
	}
	return true
}

// AttrName renders one attribute name, quoting it when needed.
func AttrName(s string) string {
	if IsIdent(s) {
		return s
	}
	return Quote(s)
}

// AttrPath renders a dotted attribute path.
func AttrPath(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = AttrName(p)
	}
	return strings.Join(parts, ".")
}

// SplitPath parses an attribute path such as
// services.nginx.virtualHosts."example.org".root into its components.
func SplitPath(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("empty attribute path")
	}
	var out []string
	for i := 0; ; {
		var part strings.Builder
		if i < len(s) && s[i] == '"' {
			i++
			closed := false
			for i < len(s) {
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					part.WriteByte(unescape(s[i+1]))
					i += 2
					continue
				}
				if c == '$' && i+1 < len(s) && s[i+1] == '{' {
					return nil, fmt.Errorf("attribute path %q: interpolation is not supported", s)
				}
				i++
				if c == '"' {
					closed = true
					break
				}
				part.WriteByte(c)
			}
			if !closed {
				return nil, fmt.Errorf("attribute path %q: unterminated quote", s)
			}
			if i < len(s) && s[i] != '.' {
				return nil, fmt.Errorf("attribute path %q: expected a dot after the closing quote", s)
			}
		} else {
			for i < len(s) && s[i] != '.' {
				c := s[i]
				if c == '"' || c == ' ' || c == '\t' || c == '\n' || c == '=' || c == ';' || c == '{' || c == '}' || c == '$' {
					return nil, fmt.Errorf("attribute path %q: unexpected %q; quote names with special characters", s, string(c))
				}
				part.WriteByte(c)
				i++
			}
		}
		if part.Len() == 0 {
			return nil, fmt.Errorf("attribute path %q: empty component", s)
		}
		out = append(out, part.String())
		if i >= len(s) {
			return out, nil
		}
		i++ // the dot
		if i >= len(s) {
			return nil, fmt.Errorf("attribute path %q: trailing dot", s)
		}
	}
}

func unescape(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 't':
		return '\t'
	case 'r':
		return '\r'
	}
	return c
}

// Quote renders s as a double-quoted Nix string with every special character
// escaped, so the result always evaluates back to s.
func Quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case '$':
			if i+1 < len(s) && s[i+1] == '{' {
				b.WriteByte('\\')
			}
			b.WriteByte('$')
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// useIndented reports whether s reads better as a ” string and survives the
// indentation stripping that form implies.
func useIndented(s string) bool {
	if !strings.Contains(strings.TrimSuffix(s, "\n"), "\n") && !(strings.HasSuffix(s, "\n") && len(s) > 1) {
		return false
	}
	// '${ would print as '''${, which Nix reads as an escaped '' followed by a
	// live interpolation, and a trailing ' would merge with the closing quotes.
	if strings.ContainsAny(s, "\r\x00") || strings.Contains(s, "'${") || strings.HasSuffix(s, "'") {
		return false
	}
	lines := strings.Split(s, "\n")
	last := lines[len(lines)-1]
	if last != "" && strings.TrimLeft(last, " ") == "" {
		return false // Nix would drop a whitespace-only last line
	}
	flush := false
	for _, l := range lines {
		if l == "" {
			continue
		}
		if strings.TrimLeft(l, " ") == "" {
			return false // trailing whitespace is invisible and easily lost
		}
		if l[0] != ' ' {
			flush = true
		}
	}
	return flush // otherwise Nix would strip indentation that belongs to s
}

func str(s string, ind int) string {
	if !useIndented(s) {
		return Quote(s)
	}
	return Indented(s, ind)
}

// Indented renders s as a ” string whose body is indented by ind+2.
func Indented(s string, ind int) string {
	var b strings.Builder
	b.WriteString("''\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		last := i == len(lines)-1
		l = strings.ReplaceAll(l, "''", "'''")
		l = strings.ReplaceAll(l, "${", "''${")
		if last {
			if l == "" {
				b.WriteString(pad(ind))
			} else {
				b.WriteString(pad(ind+2) + l)
			}
			break
		}
		if l != "" {
			b.WriteString(pad(ind+2) + l)
		}
		b.WriteByte('\n')
	}
	b.WriteString("''")
	return b.String()
}
