// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package reqlog

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMiddleware(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var seen string
	h := Middleware(log, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = ID(r.Context())
		SetUser(r.Context(), 42)
		w.(http.Flusher).Flush() // streaming still works through the recorder
		http.Error(w, "boom", http.StatusInternalServerError)
	}))

	// A well-formed incoming ID is kept and returned; the query never logged.
	req := httptest.NewRequest("GET", "https://dashboard.fc.test/verify?token=s3cret-value", nil)
	req.Header.Set(Header, "traefik-abc123")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out := buf.String()
	if seen != "traefik-abc123" || rec.Header().Get(Header) != "traefik-abc123" {
		t.Errorf("id seen %q, returned %q", seen, rec.Header().Get(Header))
	}
	for _, want := range []string{"level=ERROR", "status=500", "path=/verify", "user_id=42", "request_id=traefik-abc123"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "s3cret") || strings.Contains(out, "token") {
		t.Errorf("the query was logged: %q", out)
	}

	// A malformed ID (a header injection attempt) is replaced.
	buf.Reset()
	req = httptest.NewRequest("GET", "https://api.fc.test/v1/apps", nil)
	req.Header.Set(Header, "bad id\nlevel=ERROR")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen == "" || strings.Contains(seen, " ") || len(seen) != 16 {
		t.Errorf("generated id %q", seen)
	}
}

// A status the handler meant (the wake page's 503) is Info, not an error.
func TestExpected(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := Middleware(log, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Expected(r.Context())
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "https://x.apps.fc.test/", nil))
	if out := buf.String(); !strings.Contains(out, "level=INFO") || !strings.Contains(out, "status=503") {
		t.Errorf("expected 503 logged as %q", out)
	}
}

func TestLevel(t *testing.T) {
	cases := []struct {
		method string
		status int
		want   slog.Level
	}{
		{"GET", 200, slog.LevelDebug}, {"GET", 303, slog.LevelDebug}, {"HEAD", 200, slog.LevelDebug},
		{"GET", 401, slog.LevelDebug}, {"GET", 404, slog.LevelDebug},
		{"POST", 303, slog.LevelInfo}, {"PUT", 200, slog.LevelInfo}, {"DELETE", 204, slog.LevelInfo},
		{"POST", 401, slog.LevelInfo}, {"DELETE", 404, slog.LevelInfo}, {"POST", 422, slog.LevelInfo}, {"GET", 422, slog.LevelInfo},
		{"POST", 403, slog.LevelInfo}, {"GET", 403, slog.LevelInfo},
		{"POST", 400, slog.LevelWarn}, {"GET", 429, slog.LevelWarn},
		{"GET", 500, slog.LevelError}, {"POST", 503, slog.LevelError},
	}
	for _, c := range cases {
		if got := Level(c.method, c.status); got != c.want {
			t.Errorf("Level(%s, %d) = %v, want %v", c.method, c.status, got, c.want)
		}
	}
}
