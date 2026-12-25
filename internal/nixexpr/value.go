package nixexpr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
)

// RawKey marks a JSON object as verbatim Nix code: {"$nix": "pkgs.hello"}.
const RawKey = "$nix"

// ParseJSON decodes a JSON document into an expression.
func ParseJSON(data []byte) (Expr, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, fmt.Errorf("unexpected data after the JSON value")
	}
	return FromValue(v)
}

// IncompleteJSON finds mistakes in the code that is part of a JSON value, see
// Incomplete.
func IncompleteJSON(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	var look func(v any) error
	look = func(v any) error {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				if err := look(x); err != nil {
					return err
				}
			}
		case map[string]any:
			if code, ok := v[RawKey].(string); ok {
				return Incomplete(code)
			}
			for _, k := range slices.Sorted(maps.Keys(v)) {
				if err := look(v[k]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return look(v)
}

// FromValue converts plain Go data, as produced by encoding/json, to an
// expression. Objects of the form {"$nix": code} become verbatim code.
func FromValue(v any) (Expr, error) {
	switch v := v.(type) {
	case nil:
		return Null{}, nil
	case bool:
		return Bool(v), nil
	case string:
		return Str(v), nil
	case int:
		return Int(v), nil
	case int64:
		return Int(v), nil
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return Int(int64(v)), nil
		}
		return Float(v), nil
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return Int(i), nil
		}
		f, err := v.Float64()
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", v)
		}
		return Float(f), nil
	case []string:
		return Strings(v), nil
	case []any:
		l := make(List, 0, len(v))
		for i, x := range v {
			e, err := FromValue(x)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			l = append(l, e)
		}
		return l, nil
	case map[string]any:
		if code, ok := v[RawKey]; ok {
			s, isStr := code.(string)
			if !isStr || len(v) != 1 {
				return nil, fmt.Errorf("%q must be the only key and hold a string of Nix code", RawKey)
			}
			if err := CheckExpr(s); err != nil {
				return nil, fmt.Errorf("invalid Nix expression: %w", err)
			}
			return Raw(s), nil
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		// Alphabetical, except that people write enable and name first.
		rank := func(k string) int {
			switch k {
			case "enable":
				return 0
			case "name":
				return 1
			}
			return 2
		}
		sort.Slice(keys, func(i, j int) bool {
			if a, b := rank(keys[i]), rank(keys[j]); a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		a := Attrs{}
		for _, k := range keys {
			e, err := FromValue(v[k])
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			a.Bindings = append(a.Bindings, Binding{Path: []string{k}, Value: e})
		}
		return a, nil
	case Expr:
		return v, nil
	}
	return nil, fmt.Errorf("unsupported value of type %T", v)
}

// Code returns e as compact source for display, for example in tables.
func Code(e Expr) string {
	if s, ok := oneLine(e); ok {
		return s
	}
	return Inline(e)
}

// Leaf is one option assignment to be merged into an attribute set.
type Leaf struct {
	Path    []string
	Value   Expr
	Comment string
}

type node struct {
	name     string
	leaf     *Leaf
	children []*node
	index    map[string]*node
}

func (n *node) child(name string) *node {
	if c := n.index[name]; c != nil {
		return c
	}
	c := &node{name: name, index: map[string]*node{}}
	n.index[name] = c
	n.children = append(n.children, c)
	return c
}

// Merge nests a flat list of assignments into one attribute set, collapsing
// chains with a single entry into dotted paths. Leaves that cannot live in the
// same literal, such as `a = x;` next to `a.b = y;`, are returned as rest.
func Merge(leaves []Leaf) (set Attrs, rest []Leaf) {
	root := &node{index: map[string]*node{}}
	for i := range leaves {
		leaf := leaves[i]
		n, clash := root, len(leaf.Path) == 0
		for j, p := range leaf.Path {
			if n.leaf != nil {
				clash = true
				break
			}
			if j == len(leaf.Path)-1 {
				if c := n.index[p]; c != nil {
					clash = true
					break
				}
			}
			n = n.child(p)
		}
		if clash {
			rest = append(rest, leaf)
			continue
		}
		n.leaf = &leaf
	}
	prune(root)
	return Attrs{Bindings: root.bindings(0)}, rest
}

// prune drops branches that were created for a leaf which then clashed.
func prune(n *node) bool {
	kept := n.children[:0]
	for _, c := range n.children {
		if c.leaf != nil || prune(c) {
			kept = append(kept, c)
		}
	}
	n.children = kept
	return len(kept) > 0
}

func (n *node) bindings(depth int) []Binding {
	out := make([]Binding, 0, len(n.children))
	for _, c := range n.children {
		path := []string{c.name}
		for c.leaf == nil && len(c.children) == 1 {
			c = c.children[0]
			path = append(path, c.name)
		}
		b := Binding{Path: path}
		if c.leaf != nil {
			b.Value, b.Comment = c.leaf.Value, c.leaf.Comment
		} else {
			b.Value = Attrs{Bindings: c.bindings(depth + 1)}
		}
		out = append(out, b)
	}
	if depth < 2 {
		Space(out)
	}
	return out
}

// Space separates multi-line bindings from their neighbours with blank lines.
func Space(bs []Binding) {
	prevMulti := false
	for i := range bs {
		multi := bs[i].Comment != ""
		if !multi && bs[i].Inherit == nil {
			multi = strings.Contains(value(bs[i].Value, 0, 0), "\n")
		}
		if i > 0 && (multi || prevMulti) {
			bs[i].Gap = true
		}
		prevMulti = multi
	}
}
