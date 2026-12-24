// Package secret creates password hashes and random tokens.
package secret

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/openwall/yescrypt-go"
)

const alphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// encode64 is the base 64 variant of crypt(3), least significant bits first.
func encode64(src []byte) string {
	var b strings.Builder
	for i := 0; i < len(src); i += 3 {
		var v, bits uint
		for j := i; j < min(i+3, len(src)); j++ {
			v |= uint(src[j]) << bits
			bits += 8
		}
		for n := uint(0); n < bits; n += 6 {
			b.WriteByte(alphabet[v&63])
			v >>= 6
		}
	}
	return b.String()
}

// HashPassword returns a yescrypt hash as created by mkpasswd. It works for
// users.users.<name>.hashedPassword as well as for nixplore's own accounts.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("the password is empty")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	h, err := yescrypt.Hash([]byte(password), []byte("$y$j9T$"+encode64(salt)))
	return string(h), err
}

// CheckPassword compares a password with a hash from HashPassword.
func CheckPassword(password, hash string) bool {
	if !strings.HasPrefix(hash, "$y$") {
		return false
	}
	h, err := yescrypt.Hash([]byte(password), []byte(hash))
	return err == nil && subtle.ConstantTimeCompare(h, []byte(hash)) == 1
}

var crypted = regexp.MustCompile(`^\$(y|gy|6|5|7|2[aby])\$[./A-Za-z0-9$,=]{20,}$`)

// IsHash reports whether s is a crypt(3) password hash.
func IsHash(s string) bool { return crypted.MatchString(s) }

// Token returns a random token with a recognisable prefix.
func Token(prefix string) string {
	b := make([]byte, 24)
	rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// Digest is the form in which tokens are stored. Tokens are random, so a fast
// hash is enough.
func Digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
