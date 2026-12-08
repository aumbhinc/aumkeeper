// Package secure encrypts sensitive values, such as Social Security
// numbers, before they are stored in the database.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// prefix marks a value sealed by this package (format version 1), so
// sealed values can be told apart from old plain-text ones.
const prefix = "v1:"

// ErrNotSealed is returned by Open for a value that was not sealed here.
var ErrNotSealed = errors.New("value is not encrypted")

// Cipher encrypts and decrypts values with AES-256-GCM. GCM also detects
// tampering: a changed ciphertext fails to open instead of decrypting to
// garbage.
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher returns a Cipher for a key given as standard base64 of
// exactly 32 random bytes. Make one with: openssl rand -base64 32
func NewCipher(base64Key string) (*Cipher, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(base64Key))
	if err != nil {
		return nil, fmt.Errorf("key is not base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Seal encrypts plaintext. Each call uses a fresh random nonce, so the
// same input gives a different output every time.
func (c *Cipher) Seal(plaintext string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts a value made by Seal.
func (c *Cipher) Open(value string) (string, error) {
	if !IsSealed(value) {
		return "", ErrNotSealed
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil {
		return "", fmt.Errorf("decode: %w", err)
	}
	n := c.aead.NonceSize()
	if len(raw) < n {
		return "", errors.New("ciphertext too short")
	}
	plain, err := c.aead.Open(nil, raw[:n], raw[n:], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt: %w", err)
	}
	return string(plain), nil
}

// IsSealed reports whether value looks like the output of Seal.
func IsSealed(value string) bool { return strings.HasPrefix(value, prefix) }
