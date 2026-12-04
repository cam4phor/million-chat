// Package secret encrypts secrets at rest (design §9.5).
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
)

const keyLen = 32

// Box seals and opens values with AES-256-GCM. Errors never carry key,
// plaintext or ciphertext bytes.
type Box struct{ aead cipher.AEAD }

// NewBox builds a Box from a 32-byte key.
func NewBox(key []byte) (*Box, error) {
	if len(key) != keyLen {
		return nil, errors.New("secret: key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("secret: invalid key")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errors.New("secret: invalid key")
	}
	return &Box{aead: aead}, nil
}

// ParseKey decodes a base64 (standard or URL alphabet, padded or not) 32-byte
// key. The error never repeats the input.
func ParseKey(b64 string) ([]byte, error) {
	var key []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if key, err = enc.DecodeString(b64); err == nil {
			break
		}
	}
	if err != nil {
		return nil, errors.New("secret: key is not valid base64")
	}
	if len(key) != keyLen {
		return nil, errors.New("secret: key must decode to 32 bytes")
	}
	return key, nil
}

// Seal returns a fresh random 12-byte nonce followed by the ciphertext.
func (b *Box) Seal(plain []byte) []byte {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic("secret: no randomness: " + err.Error()) // crypto/rand does not fail on supported platforms
	}
	return b.aead.Seal(nonce, nonce, plain, nil)
}

// Open reverses Seal. A wrong key, tampering or truncation all give the same
// error.
func (b *Box) Open(ct []byte) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(ct) < n+b.aead.Overhead() {
		return nil, errors.New("secret: cannot open value")
	}
	plain, err := b.aead.Open(nil, ct[:n], ct[n:], nil)
	if err != nil {
		return nil, errors.New("secret: cannot open value")
	}
	return plain, nil
}
