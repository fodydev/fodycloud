// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/health"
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

// Intervals of the agent's status work.
var (
	HealthEvery = time.Minute
	StatusEvery = 30 * time.Second
)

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
		http.Error(w, "the status isn't known yet", http.StatusServiceUnavailable)
		return
	}
	etag := statusETag(s)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, s)
}

// reportHealth sends the server's health report every HealthEvery. The
// round trip of the previous report is sent as the link's RTT.
func (a *Agent) reportHealth(ctx context.Context) {
	failing := false
	var rtt time.Duration
	for ctx.Err() == nil {
		rep := health.Collect(ctx, a.Health)
		rep.RTTMillis = int(rtt.Milliseconds())
		start := time.Now()
		err := a.sendHealth(ctx, rep)
		switch {
		case err != nil && !failing && ctx.Err() == nil:
			a.Log.Warn("health report not sent", "err", err)
			failing = true
		case err == nil:
			rtt, failing = time.Since(start), false
		}
		sleep(ctx, HealthEvery)
	}
}

func (a *Agent) sendHealth(ctx context.Context, rep health.Report) error {
	body, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := a.post(rctx, "/v1/health", "application/json", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("health: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// statusSnapshot is the agent's copy (nil: none yet).
func (a *Agent) statusSnapshot() *statuspage.Snapshot { return a.snapshot.Load() }

// syncStatus keeps the copy of the status page up to date.
func (a *Agent) syncStatus(ctx context.Context) {
	if b, err := os.ReadFile(a.StatusFile); err == nil {
		var s statuspage.Snapshot
		if json.Unmarshal(b, &s) == nil && !s.GeneratedAt.IsZero() {
			a.snapshot.Store(&s)
		}
	}
	failing := false
	for ctx.Err() == nil {
		err := a.fetchStatus(ctx)
		switch {
		case err != nil && !failing && ctx.Err() == nil:
			a.Log.Warn("status page: can't update the copy (it keeps the last one)", "err", err)
			failing = true
		case err == nil && failing:
			a.Log.Info("status page: copy updates work again")
			failing = false
		}
		sleep(ctx, StatusEvery)
	}
}

func (a *Agent) fetchStatus(ctx context.Context) error {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, strings.TrimSuffix(a.URL, "/")+"/v1/status", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if s := a.statusSnapshot(); s != nil {
		req.Header.Set("If-None-Match", statusETag(s))
	}
	c := a.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil
	case http.StatusOK:
	default:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	var s statuspage.Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("status: invalid snapshot: %w", err)
	}
	if s.GeneratedAt.IsZero() {
		return errors.New("status: invalid snapshot: no generation time")
	}
	if err := writeFileAtomic(a.StatusFile, b); err != nil {
		return err
	}
	a.snapshot.Store(&s)
	return nil
}

// writeFileAtomic replaces path, never leaving a half-written file.
func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".status-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	if _, err := io.Copy(tmp, bytes.NewReader(b)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
