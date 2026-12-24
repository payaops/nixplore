// Package strict decodes JSON that people and agents write by hand. A
// misspelt field is an error instead of being ignored, and messages say what
// to change.
package strict

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
)

// Decode reads exactly one JSON value.
func Decode(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return explain(err, data, v)
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("there is something after the end of the JSON value")
	}
	return nil
}

func explain(err error, data []byte, v any) error {
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.Is(err, io.EOF):
		return errors.New("the JSON value is missing")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("this is not valid JSON, it ends too early")
	case errors.As(err, &syntax):
		before := data[:min(int(syntax.Offset), len(data))]
		line, column := 1+bytes.Count(before, []byte("\n")), len(before)-bytes.LastIndexByte(before, '\n')-1
		return fmt.Errorf("this is not valid JSON, line %d, column %d: %v", line, column, syntax)
	case errors.As(err, &kind):
		what := kind.Field
		if what == "" {
			what = "this"
		}
		return fmt.Errorf("%s must be %s, not %s", what, wanted(kind.Type), given(kind.Value))
	}
	text := strings.TrimPrefix(err.Error(), "json: ")
	if name, ok := strings.CutPrefix(text, "unknown field "); ok {
		known := map[string]bool{}
		fields(reflect.TypeOf(v), known, map[reflect.Type]bool{})
		if s := Similar(strings.Trim(name, `"`), known); len(s) > 0 {
			text += ", did you mean " + strings.Join(s, " or ") + "?"
		}
	}
	return errors.New(text)
}

func wanted(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return wanted(t.Elem())
	case reflect.String:
		return "a text"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a whole number"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Slice, reflect.Array:
		return "a list"
	}
	return "an object"
}

func given(value string) string {
	switch what, detail, _ := strings.Cut(value, " "); what {
	case "string":
		return "a text"
	case "number":
		if detail != "" {
			return detail
		}
		return "a number"
	case "bool":
		return "true or false"
	case "array":
		return "a list"
	case "object":
		return "an object"
	}
	return value
}

// fields collects the JSON names of all fields below a type.
func fields(t reflect.Type, names map[string]bool, seen map[reflect.Type]bool) {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Array:
		fields(t.Elem(), names, seen)
	case reflect.Struct:
		if seen[t] {
			return
		}
		seen[t] = true
		for i := range t.NumField() {
			f := t.Field(i)
			if n, _, _ := strings.Cut(f.Tag.Get("json"), ","); n != "" && n != "-" {
				names[n] = true
			}
			if f.IsExported() {
				fields(f.Type, names, seen)
			}
		}
	}
}

// Similar returns up to three names that look like a misspelt one.
func Similar(name string, names map[string]bool) []string {
	type match struct {
		name string
		cost int
	}
	var found []match
	plain := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "")) }
	want := plain(name)
	for n := range names {
		have := plain(n)
		cost := Distance(want, have)
		if len(want) > 2 && (strings.Contains(have, want) || strings.Contains(want, have) && len(have) > 2) {
			cost = min(cost, 2)
		}
		if n != name && cost <= 2 && cost < len(want) {
			found = append(found, match{n, cost})
		}
	}
	slices.SortFunc(found, func(a, b match) int {
		if a.cost != b.cost {
			return a.cost - b.cost
		}
		return strings.Compare(a.name, b.name)
	})
	var out []string
	for _, m := range found[:min(3, len(found))] {
		out = append(out, m.name)
	}
	return out
}

// Distance is the edit distance with transpositions, capped for speed.
func Distance(a, b string) int {
	if d := len(a) - len(b); d > 3 || d < -3 {
		return 4
	}
	prev2, prev, cur := make([]int, len(b)+1), make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}
