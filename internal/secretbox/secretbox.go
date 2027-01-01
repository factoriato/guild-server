// Package secretbox encrypts small secrets at rest (export credentials) with
// a key derived from GUILD_MASTER_KEY, using AES-256-GCM. The purpose string
// separates keys for different uses.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// Box seals and opens secrets for one purpose.
type Box struct{ aead cipher.AEAD }

// New derives a key for purpose from masterKey.
func New(masterKey, purpose string) (*Box, error) {
	if len(masterKey) < 16 {
		return nil, errors.New("GUILD_MASTER_KEY must be at least 16 characters")
	}
	k := sha256.Sum256([]byte("guild." + purpose + "." + masterKey))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plaintext, binding it to aad (e.g. the environment ID).
func (b *Box) Seal(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plaintext, aad), nil
}

// Open decrypts a sealed value.
func (b *Box) Open(sealed, aad []byte) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(sealed) < ns {
		return nil, errors.New("sealed value too short")
	}
	return b.aead.Open(nil, sealed[:ns], sealed[ns:], aad)
}
