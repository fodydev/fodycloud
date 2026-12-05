// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/fodydev/fodycloud/internal/fsutil"
	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// The status page on nodes.
//
// Every minute the agent sends its server's health report (POST
// /v1/health), which the control plane's status page and the admins'
// diagnostics are computed from. With the status page on, it also keeps a
// copy of the page's last snapshot (GET /v1/status, every 30 s) in a file,
// and serves it at <node>.status.apps.<domain>: when the control plane is
// down, visitors still read the last status, with a banner saying how old.

// statusETag identifies a snapshot.
func statusETag(s *statuspage.Snapshot) string {
	return `"` + strconv.FormatInt(s.GeneratedAt.UnixNano(), 36) + `"`
}

func (h *Hub) health(w http.ResponseWriter, r *http.Request, node string) {
	var rep health.Report
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&rep); err != nil {
		http.Error(w, "invalid health report", http.StatusBadRequest)
		return
	}
	if err := h.Health(r.Context(), node, rep); err != nil {
		h.Log.Error("health report", "node", node, "err", err)
		http.Error(w, "report not stored", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) status(w http.ResponseWriter, r *http.Request, _ string) {
	s := h.Status()
	if s == nil {
		http.Error(w, statuspage.ErrUnknown.Error(), http.StatusServiceUnavailable)
		return
	}
	serveWithETag(w, r, statusETag(s), s)
}

// reportHealth sends the server's health report every health.Every. The
// round trip of the previous report is sent as the link's RTT.
func (a *Agent) reportHealth(ctx context.Context) {
	var rtt time.Duration
	periodic.Every(ctx, health.Every, periodic.Logged(a.Log, "health report", func(ctx context.Context) error {
		rep := health.Collect(ctx, a.Health)
		rep.RTTMillis = int(rtt.Milliseconds())
		start := time.Now()
		if err := a.send(ctx, "health", "/v1/health", rep); err != nil {
			return err
		}
		rtt = time.Since(start)
		return nil
	}))
}

// statusSnapshot is the agent's copy (nil: none yet).
func (a *Agent) statusSnapshot() *statuspage.Snapshot { return a.snapshot.Load() }

// syncStatus keeps the copy of the status page up to date (on failure, it
// keeps serving the last one).
func (a *Agent) syncStatus(ctx context.Context) {
	if b, err := os.ReadFile(a.StatusFile); err == nil {
		if s, err := parseSnapshot(b); err == nil {
			a.snapshot.Store(s)
		}
	}
	periodic.Every(ctx, statuspage.Every, periodic.Logged(a.Log, "status page copy", a.fetchStatus))
}

func (a *Agent) fetchStatus(ctx context.Context) error {
	etag := ""
	if s := a.statusSnapshot(); s != nil {
		etag = statusETag(s)
	}
	b, err := a.fetchIfChanged(ctx, "status", "/v1/status", etag, maxSnapshot)
	if err != nil || b == nil {
		return err
	}
	s, err := parseSnapshot(b)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	if err := fsutil.WriteFileAtomic(a.StatusFile, b, 0o644); err != nil {
		return err
	}
	a.snapshot.Store(s)
	return nil
}

// maxSnapshot bounds a snapshot's size.
const maxSnapshot = 8 << 20

func parseSnapshot(b []byte) (*statuspage.Snapshot, error) {
	var s statuspage.Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("invalid snapshot: %w", err)
	}
	if s.GeneratedAt.IsZero() {
		return nil, errors.New("invalid snapshot: no generation time")
	}
	return &s, nil
}
