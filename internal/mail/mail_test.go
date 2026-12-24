package mail

import "testing"

func TestNormal(t *testing.T) {
	for in, want := range map[string]string{"Kim@Example.org ": "kim@example.org", "a+b@c.d": "a+b@c.d", "kim": "", "": "", "Kim <kim@example.org>": "", "a@b\r\nBcc: c@d": "",
		"\u212aim@example.org": "", `"a b"@c.d`: "", "a@b,c@d": "", "a b@c.d": ""} {
		if got, ok := Normal(in); got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}

func TestNew(t *testing.T) {
	for _, x := range [][3]string{{"mail.example.org", "", "a@b.c"}, {"http://x", "", "a@b.c"}, {"smtp://a:b@x", "", "a@b.c"}, {"smtp://a@x", "", "a@b.c"}, {"smtp://x", "", ""}} {
		if _, err := New(x[0], x[1], x[2]); err == nil {
			t.Errorf("%q is accepted", x)
		}
	}
	s, err := New("smtps://me%40example.org@mail.example.org", "p", "nixplore <n@example.org>")
	if err != nil || s.port != "465" || s.user != "me@example.org" || !s.direct || s.from.Address != "n@example.org" {
		t.Errorf("%+v %v", s, err)
	}
}
