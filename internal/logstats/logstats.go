// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package logstats counts the process's error lines per component, so an
// operator can alert on a rate (fodycloud_log_errors_total in
// GET /v1/admin/metrics) instead of reading logs to notice a failing part.
package logstats

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
)

var errs sync.Map // component -> *atomic.Int64

// Wrap counts the records at Error or above that h handles, by their
// "component" attribute ("" when there is none).
func Wrap(h slog.Handler) slog.Handler { return &handler{inner: h} }

type handler struct {
	inner     slog.Handler
	component string
}

func (h *handler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelError || h.inner.Enabled(ctx, l)
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		c := h.component
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "component" {
				c = a.Value.String()
				return false
			}
			return true
		})
		n, _ := errs.LoadOrStore(c, new(atomic.Int64))
		n.(*atomic.Int64).Add(1)
	}
	if !h.inner.Enabled(ctx, r.Level) {
		return nil
	}
	return h.inner.Handle(ctx, r)
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	c := h.component
	for _, a := range as {
		if a.Key == "component" {
			c = a.Value.String()
		}
	}
	return &handler{inner: h.inner.WithAttrs(as), component: c}
}

func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{inner: h.inner.WithGroup(name), component: h.component}
}

// Errors returns the error lines counted so far, by component.
func Errors() map[string]int64 {
	m := map[string]int64{}
	errs.Range(func(k, v any) bool {
		m[k.(string)] = v.(*atomic.Int64).Load()
		return true
	})
	return m
}
