// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package reqlog logs one line per HTTP request, with a request ID that
// follows it through Traefik's access log, the control plane and the node
// agents, and the account that made it (set by the handlers once they
// authenticate it).
//
// Levels: Debug for answers below 400 and for 401/404 (routine), Warn for
// other 4xx, Error for 5xx. The query string is never logged: verification
// and reset links carry tokens there.
package reqlog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"regexp"
	"sync/atomic"
	"time"
)

// Header carries the request ID, from Traefik or another FodyCloud server.
const Header = "X-Request-Id"

// info is what handlers add to the request's line.
type info struct {
	id      string
	userID  atomic.Int64
	adminID atomic.Int64
}

type ctxKey struct{}

var validID = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

func newID() string {
	b := make([]byte, 8)
	rand.Read(b) //nolint:errcheck // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// Middleware wraps h: it gives the request an ID (the incoming header's
// when it is well formed), returns it in the response, and logs the request
// when it ends.
func Middleware(log *slog.Logger, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(Header)
		if !validID.MatchString(id) {
			id = newID()
		}
		in := &info{id: id}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, in))
		r.Header.Set(Header, id)
		w.Header().Set(Header, id)
		rec := &recorder{ResponseWriter: w}
		start := time.Now()
		h.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		attrs := []any{"method", r.Method, "host", r.Host, "path", r.URL.Path, "status", status,
			"bytes", rec.bytes, "duration_ms", time.Since(start).Milliseconds(), "request_id", id}
		if u := in.userID.Load(); u != 0 {
			attrs = append(attrs, "user_id", u)
		}
		if a := in.adminID.Load(); a != 0 {
			attrs = append(attrs, "admin_id", a)
		}
		log.Log(r.Context(), Level(r.Method, status), "request", attrs...)
	})
}

// Level is the level a request is logged at. Production runs at Info, so
// it shows every change (POST, PUT, PATCH, DELETE) with its account and
// request ID, and never the pages and polls that only read (Debug). A
// refusal the client caused is Info (401, 404, 422: a GET's 401 or 404 stays
// Debug, as scanners make many), other 4xx are Warn, 5xx Error.
func Level(method string, status int) slog.Level {
	read := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
	switch {
	case status >= 500:
		return slog.LevelError
	case status == http.StatusUnauthorized || status == http.StatusNotFound:
		if read {
			return slog.LevelDebug
		}
		return slog.LevelInfo
	case status == http.StatusUnprocessableEntity:
		return slog.LevelInfo
	case status >= 400:
		return slog.LevelWarn
	case read:
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

func from(ctx context.Context) *info {
	in, _ := ctx.Value(ctxKey{}).(*info)
	return in
}

// ID returns the request's ID ("" outside Middleware).
func ID(ctx context.Context) string {
	if in := from(ctx); in != nil {
		return in.id
	}
	return ""
}

// SetUser records the student who made the request.
func SetUser(ctx context.Context, id int64) {
	if in := from(ctx); in != nil {
		in.userID.Store(id)
	}
}

// SetAdmin records the admin who made the request.
func SetAdmin(ctx context.Context, id int64) {
	if in := from(ctx); in != nil {
		in.adminID.Store(id)
	}
}

// recorder notes the status and size of the answer. It keeps streaming
// working: Flush and Unwrap (http.ResponseController) reach the original.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
