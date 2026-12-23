// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package logtest gives tests a logger that enforces the logging rules
// (AGENTS.md, Logging): every line has a component, and no line holds a
// secret (a student or admin token, a sealed value, a password or a query
// string's token or code). A test that makes the code under it log such a
// line fails, so the rules are checked on every go test, not only by the VM
// suite's grep.
package logtest

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"sync"
	"testing"
)

// Secret matches what a log line must never hold. The keys token= and
// session= with an 8-hex value (auth.HashPrefix) are allowed.
var Secret = regexp.MustCompile(`fca?_[A-Za-z0-9_-]{16,}|fcs1:|\bpassword=|[?&](token|code|state)=`)

// New returns a logger whose lines are checked when the test ends; they're
// also written to the test's log (shown with go test -v or on failure).
func New(t testing.TB) *slog.Logger {
	t.Helper()
	c := &checker{}
	t.Cleanup(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, p := range c.problems {
			t.Error(p)
		}
	})
	return slog.New(&handler{c: c, t: t})
}

type checker struct {
	mu       sync.Mutex
	problems []string
}

type handler struct {
	c         *checker
	t         testing.TB
	attrs     []slog.Attr
	component bool
}

func (h *handler) Enabled(context.Context, slog.Level) bool { return true }

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	var b bytes.Buffer
	th := slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}})
	_ = th.WithAttrs(h.attrs).Handle(context.Background(), r)
	line := b.String()
	component := h.component
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "component" {
			component = true
		}
		return true
	})
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if !component {
		h.c.problems = append(h.c.problems, "log line without a component: "+line)
	}
	if m := Secret.FindString(line); m != "" {
		h.c.problems = append(h.c.problems, "log line holds a secret ("+m+"…): "+line)
	}
	h.t.Log(line)
	return nil
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	n := *h
	n.attrs = append(append([]slog.Attr{}, h.attrs...), as...)
	for _, a := range as {
		if a.Key == "component" {
			n.component = true
		}
	}
	return &n
}

// WithGroup is not used by the platform's loggers; the group's attributes
// stay at the top level here, which is enough to check them.
func (h *handler) WithGroup(string) slog.Handler { return h }
