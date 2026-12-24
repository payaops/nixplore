package strict

import (
	"slices"
	"testing"
)

type unit struct {
	Name     string            `json:"name"`
	Packages []string          `json:"packages"`
	Disk     *disk             `json:"disk"`
	Env      map[string]string `json:"env"`
}

type disk struct {
	Encrypt bool `json:"encrypt"`
	SwapGiB int  `json:"swap_gib"`
}

func TestDecode(t *testing.T) {
	for in, want := range map[string]string{
		`{"name":"a","packages":["b"],"disk":{"swap_gib":4}}`: "",
		` {} `:                       "",
		``:                           "the JSON value is missing",
		`{`:                          "this is not valid JSON, it ends too early",
		"{\n  \"name\": x\n}":        "this is not valid JSON, line 2, column 11: invalid character 'x' looking for beginning of value",
		`{} {}`:                      "there is something after the end of the JSON value",
		`[]`:                         "this must be an object, not a list",
		`{"name":5}`:                 "name must be a text, not a number",
		`{"packages":"vim"}`:         "packages must be a list, not a text",
		`{"disk":{"encrypt":"yes"}}`: "disk.encrypt must be true or false, not a text",
		`{"disk":{"swap_gib":1.5}}`:  "disk.swap_gib must be a whole number, not 1.5",
		`{"disk":true}`:              "disk must be an object, not true or false",
		`{"env":{"A":[1]}}`:          "env.A must be a text, not a list",
		`{"packges":[]}`:             `unknown field "packges", did you mean packages?`,
		`{"disk":{"swapGib":1}}`:     `unknown field "swapGib", did you mean swap_gib?`,
		`{"somethingelse":[]}`:       `unknown field "somethingelse"`,
	} {
		got := ""
		if err := Decode([]byte(in), new(unit)); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestSimilar(t *testing.T) {
	names := map[string]bool{"packages": true, "package": true, "options": true, "id": true}
	for in, want := range map[string][]string{"pakages": {"packages", "package"}, "Options": {"options"}, "xy": nil} {
		if got := Similar(in, names); !slices.Equal(got, want) {
			t.Errorf("Similar(%s) = %v, want %v", in, got, want)
		}
	}
	for _, x := range []struct {
		a, b string
		want int
	}{{"", "", 0}, {"a", "b", 1}, {"ab", "ba", 1}, {"firefox", "fierfox", 1}, {"abc", "abcdefgh", 4}} {
		if got := Distance(x.a, x.b); got != x.want {
			t.Errorf("Distance(%s, %s) = %d, want %d", x.a, x.b, got, x.want)
		}
	}
}
