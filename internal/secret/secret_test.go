package secret

import (
	"os/exec"
	"strings"
	"testing"
)

func TestPassword(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !IsHash(h) || !CheckPassword("correct horse", h) || CheckPassword("wrong", h) || CheckPassword("", h) {
		t.Errorf("hash %q does not verify", h)
	}
	if other, _ := HashPassword("correct horse"); other == h {
		t.Error("the salt is not random")
	}
	if _, err := HashPassword(""); err == nil {
		t.Error("an empty password should be refused")
	}
	for _, s := range []string{"", "hunter2", "$y$", "$1$abc", "$6$ rounds"} {
		if IsHash(s) {
			t.Errorf("%q is not a hash", s)
		}
	}
	// The system's own crypt(3) has to agree, that is what checks logins.
	perl, err := exec.LookPath("perl")
	if err != nil {
		t.Skip("perl is not installed")
	}
	out, err := exec.Command(perl, "-e", "print crypt($ARGV[0], $ARGV[1]) // ''", "correct horse", h).Output()
	if err != nil || !strings.HasPrefix(string(out), "$y$") {
		t.Skipf("this perl does not support yescrypt: %q, %v", out, err)
	}
	if string(out) != h {
		t.Errorf("crypt(3) says %s, we say %s", out, h)
	}
}

func TestToken(t *testing.T) {
	a, b := Token("npx_"), Token("npx_")
	if a == b || len(a) != 52 || Digest(a) == Digest(b) || len(Digest(a)) != 64 {
		t.Errorf("%s %s", a, b)
	}
}
