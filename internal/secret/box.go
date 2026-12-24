package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Box encrypts secrets that have to be readable again, such as tokens for
// other services. Passwords are hashed instead.
type Box struct{ aead cipher.AEAD }

const sealed = "enc:v1:"

// NewBox makes a box from the content of a key file.
func NewBox(key string) (*Box, error) {
	key = strings.TrimSpace(key)
	if len(key) < 32 {
		return nil, errors.New("the key needs at least 32 random characters, such as the output of: openssl rand -hex 32")
	}
	sum := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &Box{aead}, err
}

// OpenBox reads a key file. With create, a missing one is made.
func OpenBox(path string, create bool) (*Box, error) {
	data, err := os.ReadFile(path)
	if create && errors.Is(err, fs.ErrNotExist) {
		if err := WriteNew(path, Token("")+Token("")+"\n"); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		data, err = os.ReadFile(path) // another process may have been faster
	}
	if err != nil {
		return nil, fmt.Errorf("the key for the secrets in the database cannot be read: %w", err)
	}
	b, err := NewBox(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return b, nil
}

// Seal encrypts a text. place says where it is stored, so that it cannot be
// moved to another place. An empty text stays empty.
func (b *Box) Seal(text, place string) string {
	if text == "" {
		return ""
	}
	nonce := make([]byte, b.aead.NonceSize())
	rand.Read(nonce)
	return sealed + base64.RawStdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, []byte(text), []byte(place)))
}

// Open decrypts what Seal returned for the same place.
func (b *Box) Open(text, place string) (string, error) {
	if text == "" {
		return "", nil
	}
	data, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(text, sealed))
	if n := b.aead.NonceSize(); IsSealed(text) && err == nil && len(data) > n {
		if out, err := b.aead.Open(nil, data[:n], data[n:], []byte(place)); err == nil {
			return string(out), nil
		}
	}
	return "", errors.New("the secret cannot be decrypted, the key has changed")
}

// IsSealed reports whether a text comes from Seal.
func IsSealed(text string) bool { return strings.HasPrefix(text, sealed) }

// WriteNew writes a new private file. Others see all of it or nothing, and a
// file that exists stays.
func WriteNew(path, text string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}
