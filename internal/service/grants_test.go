// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"regexp"
	"slices"
	"testing"
)

func TestGrantCodes(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		c, err := newGrantCode()
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`^[A-HJ-NP-Z2-9]{4}(-[A-HJ-NP-Z2-9]{4}){3}$`).MatchString(c) {
			t.Fatalf("code %q has the wrong shape", c)
		}
		if seen[c] {
			t.Fatalf("code %q came twice", c)
		}
		seen[c] = true
		n := normalizeGrantCode(c)
		for _, typed := range []string{c, " " + c + " ", n, "  " + c[:9] + " " + c[10:]} {
			if got := normalizeGrantCode(typed); got != n {
				t.Errorf("normalize(%q) = %q, want %q", typed, got, n)
			}
		}
		lower := []rune(c)
		for i, r := range lower {
			if r >= 'A' && r <= 'Z' {
				lower[i] = r + 'a' - 'A'
			}
		}
		if got := normalizeGrantCode(string(lower)); got != n {
			t.Errorf("a code typed in lower case: %q, want %q", got, n)
		}
	}
	for _, bad := range []string{"", "ABCD", "ABCD-EFGH-JKLM-NPQ0", "ABCD-EFGH-JKLM-NPQRS", "ABCD-EFGH-JKLM-NPQ!"} {
		if got := normalizeGrantCode(bad); got != "" {
			t.Errorf("normalize(%q) = %q, want refused", bad, got)
		}
	}
}

func TestEmailDomains(t *testing.T) {
	for email, want := range map[string][]string{
		"ada@uni.example":           {"uni.example"},
		"ada@CS.Uni.Example":        {"cs.uni.example", "uni.example"},
		"ada@a.b.uni.example":       {"a.b.uni.example", "b.uni.example", "uni.example"},
		"not-an-email":              nil,
		"ada@localhost":             nil,
		"weird@name@uni.example":    {"uni.example"},
		"ada@uni.example.evil.test": {"uni.example.evil.test", "example.evil.test", "evil.test"},
	} {
		if got := emailDomains(email); !slices.Equal(got, want) {
			t.Errorf("emailDomains(%q) = %q, want %q", email, got, want)
		}
	}
}
