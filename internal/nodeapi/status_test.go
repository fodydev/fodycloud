// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// The agent sends its health report and keeps a copy of the status page,
// which it serves on its status host, with a banner once stale.
func TestStatusCopy(t *testing.T) {
	var mu sync.Mutex
	var got []health.Report
	var gotNode string
	gen := time.Now().UTC().Add(-time.Minute)
	snap := &statuspage.Snapshot{GeneratedAt: gen, Status: statuspage.Operational,
		Regions: []statuspage.Region{{Name: "cm", Label: "Cameroon", Status: statuspage.Operational}}}
	h := &Hub{Log: slog.New(slog.DiscardHandler),
		Auth: func(_ context.Context, tok string) (string, error) {
			if tok == "fcn_good" {
				return "cm-1", nil
			}
			return "", errors.New("bad token")
		},
		Health: func(_ context.Context, node string, r health.Report) error {
			mu.Lock()
			defer mu.Unlock()
			gotNode, got = node, append(got, r)
			return nil
		},
		Status: func() *statuspage.Snapshot { return snap },
	}
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "status.json")
	a := &Agent{URL: srv.URL, Token: "fcn_good", Log: slog.New(slog.DiscardHandler), StatusHost: "cm-1.status.apps.fodycloud.example",
		StatusFile: file, Region: "cm"}
	ctx := context.Background()

	if err := a.send(ctx, "health", "/v1/health", health.Report{At: gen, DiskPercent: 42}); err != nil {
		t.Fatal(err)
	}
	if gotNode != "cm-1" || len(got) != 1 || got[0].DiskPercent != 42 {
		t.Fatalf("health report: node %q, %+v", gotNode, got)
	}

	// No copy yet: the page says so.
	page := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "https://cm-1.status.apps.fodycloud.example/", nil)
		a.WakeHandler().ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Body)
		return string(b)
	}
	if p := page(); !strings.Contains(p, "isn't known yet") {
		t.Fatalf("no copy: %q", p)
	}
	if err := a.fetchStatus(ctx); err != nil {
		t.Fatal(err)
	}
	if p := page(); !strings.Contains(p, "A copy served by the server in Cameroon") || strings.Contains(p, "hasn't reported") {
		t.Fatalf("fresh copy: %q", p)
	}
	// Unchanged: 304, nothing rewritten.
	if err := a.fetchStatus(ctx); err != nil {
		t.Fatal(err)
	}

	// A new agent (a restart) reads the file; the control plane is gone,
	// and the copy is three minutes old.
	srv.Close()
	b := &Agent{URL: srv.URL, Token: "fcn_good", Log: a.Log, StatusHost: a.StatusHost, StatusFile: file, Region: "cm"}
	sctx, cancel := context.WithCancel(ctx)
	cancel() // read the file only
	b.syncStatus(sctx)
	if b.statusSnapshot() == nil || !b.statusSnapshot().GeneratedAt.Equal(gen) {
		t.Fatalf("the copy wasn't read back: %+v", b.statusSnapshot())
	}
	b.snapshot.Load().GeneratedAt = gen.Add(-2 * time.Minute)
	rec := httptest.NewRecorder()
	b.WakeHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://cm-1.status.apps.fodycloud.example/", nil))
	if !strings.Contains(rec.Body.String(), "hasn't reported since") {
		t.Fatalf("stale copy without its banner: %s", rec.Body.String())
	}
	if err := b.fetchStatus(ctx); err == nil {
		t.Error("a fetch from a stopped control plane worked")
	}
}
