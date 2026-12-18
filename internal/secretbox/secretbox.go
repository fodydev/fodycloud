// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package secretbox encrypts the secrets FodyCloud keeps in its database
// (students' environment variables, their databases' and caches'
// passwords), so a copy of the database or of its backups doesn't reveal
// them without the platform's key, which lives in the server's
// configuration (FC_SECRETS_KEY), never in the database.
//
// A sealed value is "fcs1:<key id>:<base64url(nonce || ciphertext)>",
// XChaCha20-Poly1305 with a random 24-byte nonce. The caller passes a
// context (e.g. "env:42:API_KEY") that is authenticated with the value, so
// a value copied to another row or app fails to open. The key id names the
// key that sealed a value: a Box can hold older keys to open values sealed
// before a key change.
package secretbox

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
)

// Prefix starts every sealed value.
const Prefix = "fcs1:"

// KeySize is the size of a platform key, in bytes.
const KeySize = 32

// ErrOpen means a value can't be opened: wrong key, wrong context, or
// altered.
var ErrOpen = errors.New("secretbox: the value can't be decrypted (wrong key, or altered)")

// Box seals with its first key and opens with any of them.
type Box struct {
	current string
	aeads   map[string]cipher.AEAD
}

// New returns a Box for the given keys, the first one current. Each key is
// KeySize random bytes.
func New(keys ...[]byte) (*Box, error) {
	if len(keys) == 0 {
		return nil, errors.New("secretbox: no key")
	}
	b := &Box{aeads: map[string]cipher.AEAD{}}
	for i, k := range keys {
		if len(k) != KeySize {
			return nil, fmt.Errorf("secretbox: key %d is %d bytes, want %d", i+1, len(k), KeySize)
		}
		enc, err := hkdf.Key(sha256.New, k, nil, "fodycloud secretbox v1 encryption", chacha20poly1305.KeySize)
		if err != nil {
			return nil, err
		}
		idb, err := hkdf.Key(sha256.New, k, nil, "fodycloud secretbox v1 key id", 4)
		if err != nil {
			return nil, err
		}
		aead, err := chacha20poly1305.NewX(enc)
		if err != nil {
			return nil, err
		}
		id := hex.EncodeToString(idb)
		if _, dup := b.aeads[id]; dup {
			return nil, fmt.Errorf("secretbox: key %d is given twice", i+1)
		}
		b.aeads[id] = aead
		if i == 0 {
			b.current = id
		}
	}
	return b, nil
}

// ParseKeys reads a comma-separated list of base64 keys (standard or URL
// alphabet, padded or not), the first one current.
func ParseKeys(s string) ([][]byte, error) {
	var keys [][]byte
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var k []byte
		var err error
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if k, err = enc.DecodeString(part); err == nil {
				break
			}
		}
		if err != nil {
			return nil, fmt.Errorf("secretbox: a key isn't base64: %w", err)
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, errors.New("secretbox: no key")
	}
	return keys, nil
}

// Seal encrypts plain for the given context.
func (b *Box) Seal(plain, context string) (string, error) {
	aead := b.aeads[b.current]
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plain)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := aead.Seal(nonce, nonce, []byte(plain), []byte(context))
	return Prefix + b.current + ":" + base64.RawURLEncoding.EncodeToString(out), nil
}

// Open decrypts a value sealed for the same context.
func (b *Box) Open(sealed, context string) (string, error) {
	rest, ok := strings.CutPrefix(sealed, Prefix)
	if !ok {
		return "", ErrOpen
	}
	id, data, ok := strings.Cut(rest, ":")
	if !ok {
		return "", ErrOpen
	}
	aead, ok := b.aeads[id]
	if !ok {
		return "", fmt.Errorf("secretbox: sealed with key %s, which isn't configured", id)
	}
	raw, err := base64.RawURLEncoding.DecodeString(data)
	if err != nil || len(raw) < aead.NonceSize()+aead.Overhead() {
		return "", ErrOpen
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], []byte(context))
	if err != nil {
		return "", ErrOpen
	}
	return string(plain), nil
}

// Current is the id of the key that seals new values.
func (b *Box) Current() string { return b.current }

// Stale reports whether sealed was sealed with another key than the
// current one (to seal it again after a key change).
func (b *Box) Stale(sealed string) bool {
	rest, _ := strings.CutPrefix(sealed, Prefix)
	id, _, _ := strings.Cut(rest, ":")
	return id != b.current
}
