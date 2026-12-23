// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package logtest

import (
	"strings"
	"testing"
)

// fakeT records the checker's errors instead of failing this test.
type fakeT struct {
	testing.TB
	errs     []string
	cleanups []func()
}

func (f *fakeT) Helper()           {}
func (f *fakeT) Log(...any)        {}
func (f *fakeT) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }
func (f *fakeT) Error(args ...any) { f.errs = append(f.errs, args[0].(string)) }
func (f *fakeT) end() {
	for _, fn := range f.cleanups {
		fn()
	}
}

func TestRules(t *testing.T) {
	ok := &fakeT{TB: t}
	log := New(ok).With("component", "web")
	log.Info("token refused", "token", "30c96512", "session", "8baf27bd", "path", "/v1/apps")
	log.Info("request", "path", "/verify")
	ok.end()
	if len(ok.errs) != 0 {
		t.Errorf("allowed lines refused: %v", ok.errs)
	}

	bad := &fakeT{TB: t}
	log = New(bad)
	log.Info("no component")
	c := log.With("component", "auth")
	c.Info("leak", "tok", "fc_"+strings.Repeat("a", 40))
	c.Info("leak", "tok", "fca_"+strings.Repeat("B", 40))
	c.Info("leak", "env", "fcs1:k1:abc")
	c.Info("leak", "password", "hunter2")
	c.Info("leak", "url", "/verify?token=abc")
	c.Info("leak", "url", "/auth/codeberg/callback?state=x&code=abc")
	bad.end()
	if len(bad.errs) != 7 {
		t.Fatalf("got %d problems, want 7: %v", len(bad.errs), bad.errs)
	}
	if !strings.Contains(bad.errs[0], "without a component") {
		t.Errorf("first: %s", bad.errs[0])
	}
}
