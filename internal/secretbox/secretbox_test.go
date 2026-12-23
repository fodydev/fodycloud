// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package secretbox

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func key(b byte) []byte { return bytes.Repeat([]byte{b}, KeySize) }

func TestSealOpen(t *testing.T) {
	b, err := New(key(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"", "hunter2", strings.Repeat("é", 5000)} {
		s, err := b.Seal(plain, "env:1:K")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(s, Prefix+b.Current()+":") || (plain != "" && strings.Contains(s, plain)) {
			t.Fatalf("sealed %q as %q", plain, s)
		}
		got, err := b.Open(s, "env:1:K")
		if err != nil || got != plain {
			t.Fatalf("Open = %q, %v; want %q", got, err, plain)
		}
	}
	a, _ := b.Seal("x", "c")
	c, _ := b.Seal("x", "c")
	if a == c {
		t.Error("two seals of the same value are equal (nonce reused?)")
	}
}

func TestOpenRefuses(t *testing.T) {
	b, _ := New(key(1))
	s, _ := b.Seal("secret", "env:1:K")
	other, _ := New(key(2))
	altered := s[:len(s)-2] + "AA"
	if altered == s {
		altered = s[:len(s)-2] + "BB"
	}
	cases := map[string]func() (string, error){
		"another context":  func() (string, error) { return b.Open(s, "env:2:K") },
		"altered":          func() (string, error) { return b.Open(altered, "env:1:K") },
		"plain text":       func() (string, error) { return b.Open("secret", "env:1:K") },
		"truncated":        func() (string, error) { return b.Open(Prefix+b.Current()+":AAAA", "env:1:K") },
		"another key":      func() (string, error) { return other.Open(s, "env:1:K") },
		"no key id":        func() (string, error) { return b.Open(Prefix+"abc", "env:1:K") },
		"bad base64":       func() (string, error) { return b.Open(Prefix+b.Current()+":!!!", "env:1:K") },
		"empty":            func() (string, error) { return b.Open("", "env:1:K") },
		"right key, wrong": func() (string, error) { return b.Open(strings.Replace(s, ":", ":0", 1), "env:1:K") },
	}
	for name, f := range cases {
		if got, err := f(); err == nil {
			t.Errorf("%s: opened as %q", name, got)
		}
	}
	if _, err := b.Open(s, "env:2:K"); !errors.Is(err, ErrOpen) {
		t.Errorf("wrong context: %v, want ErrOpen", err)
	}
}

func TestKeyChange(t *testing.T) {
	old, _ := New(key(1))
	s, _ := old.Seal("v", "c")
	b, err := New(key(2), key(1))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b.Open(s, "c"); err != nil || got != "v" {
		t.Fatalf("older key: %q, %v", got, err)
	}
	if !b.Stale(s) {
		t.Error("a value of the older key isn't stale")
	}
	n, _ := b.Seal("v", "c")
	if b.Stale(n) || old.Current() == b.Current() {
		t.Error("new values must use the first key")
	}
}

func TestNewAndParseKeys(t *testing.T) {
	if _, err := New(); err == nil {
		t.Error("no key accepted")
	}
	if _, err := New(key(1)[:16]); err == nil {
		t.Error("short key accepted")
	}
	if _, err := New(key(1), key(1)); err == nil {
		t.Error("duplicate key accepted")
	}
	k1 := base64.StdEncoding.EncodeToString(key(1))
	k2 := base64.RawURLEncoding.EncodeToString(key(2))
	keys, err := ParseKeys(" " + k1 + " , " + k2 + ",")
	if err != nil || len(keys) != 2 || !bytes.Equal(keys[0], key(1)) || !bytes.Equal(keys[1], key(2)) {
		t.Fatalf("ParseKeys = %v, %v", keys, err)
	}
	for _, bad := range []string{"", " , ", "not base64!"} {
		if _, err := ParseKeys(bad); err == nil {
			t.Errorf("ParseKeys(%q) accepted", bad)
		}
	}
}
