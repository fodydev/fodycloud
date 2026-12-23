// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/periodic"
)

// Waking a node's apps while the control plane is down. The agent forwards
// every visitor of a sleeping app to the control plane, which starts it and
// shows the waking page. When the control plane can't be reached, the agent
// starts the app itself, if it's on the list the control plane publishes
// (GET /v1/wakeable: this node's sleeping apps by host), and reports it once
// the control plane is back (POST /v1/woken), which stops it again if it
// shouldn't run. The list is kept in memory: an agent restarted during an
// outage wakes nothing until it gets the list again.

// HubHeader marks the control plane's answers to forwarded visitors, so the
// agent tells them from its Traefik's errors (502, 503, 504) when the
// control plane's container is down.
const HubHeader = "X-Fodycloud-Hub"

// wakeEvery is how often the agent fetches its list and sends its reports.
const wakeEvery = 15 * time.Second

// maxWakeable bounds the list's size.
const maxWakeable = 4 << 20

func (h *Hub) wakeable(w http.ResponseWriter, r *http.Request, node string) {
	hosts, err := h.Wakeable(r.Context(), node)
	if err != nil {
		h.Log.Error("wakeable apps", "node", node, "err", err)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(hosts) //nolint:errcheck
}

func (h *Hub) woken(w http.ResponseWriter, r *http.Request, node string) {
	var apps []string
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&apps); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := h.Woken(r.Context(), node, apps); err != nil {
		h.Log.Error("apps woken by their server", "node", node, "err", err)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// syncWakes keeps the list of the apps this agent may wake, and sends the
// reports of the apps it woke, until ctx is cancelled.
func (a *Agent) syncWakes(ctx context.Context) {
	periodic.Every(ctx, wakeEvery, periodic.Logged(a.Log, "wakeable apps", a.syncWakesOnce))
}

func (a *Agent) syncWakesOnce(ctx context.Context) error {
	if report := a.wokenApps(); len(report) > 0 {
		if err := a.report(ctx, report); err != nil {
			return err
		}
		a.reported(report)
	}
	b, err := a.fetchIfChanged(ctx, "wakeable apps", "/v1/wakeable", "", maxWakeable)
	if err != nil {
		return err
	}
	var hosts map[string]string
	if err := json.Unmarshal(b, &hosts); err != nil {
		return fmt.Errorf("wakeable apps: %w", err)
	}
	a.mu.Lock()
	a.wakeable = hosts
	a.mu.Unlock()
	return nil
}

// report sends the apps woken here to the control plane.
func (a *Agent) report(ctx context.Context, apps []string) error {
	body, err := json.Marshal(apps)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := a.request(rctx, http.MethodPost, "/v1/woken", body, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return httpError("woken apps", resp)
	}
	return nil
}

func (a *Agent) wokenApps() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.woken)
}

// reported forgets the apps whose wake the control plane recorded.
func (a *Agent) reported(apps []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.woken = slices.DeleteFunc(a.woken, func(s string) bool { return slices.Contains(apps, s) })
	maps.DeleteFunc(a.wokeHosts, func(_, x string) bool { return slices.Contains(apps, x) })
}

// wakeLocally starts the app of host when the control plane published it as
// wakeable, and reports whether it's started or starting (another visitor's
// request started it). The app leaves the list: one start per outage.
func (a *Agent) wakeLocally(ctx context.Context, host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	a.mu.Lock()
	if _, done := a.wokeHosts[host]; done {
		a.mu.Unlock()
		return true
	}
	app, ok := a.wakeable[host]
	if ok {
		if a.wokeHosts == nil {
			a.wokeHosts = map[string]string{}
		}
		for h, x := range a.wakeable {
			if x == app {
				delete(a.wakeable, h)
				a.wokeHosts[h] = app
			}
		}
	}
	a.mu.Unlock()
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	_, err := a.Runtime.Start(ctx, app)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.Log.Error("wake an app while the control plane is unreachable", "app", app, "err", err)
		maps.DeleteFunc(a.wokeHosts, func(_, x string) bool { return x == app })
		return false
	}
	a.woken = append(a.woken, app)
	a.Log.Info("app woken while the control plane is unreachable", "app", app)
	return true
}

// wakingPage is the agent's own page while it wakes an app: the control
// plane's, with its styles, can't be reached.
const wakingPage = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="5">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>Waking up…</title></head>
<body><h1>This app is waking up</h1><p>It was asleep after a while without visitors. This page reloads in a few seconds.</p></body></html>
`
