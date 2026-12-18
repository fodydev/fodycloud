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
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fodydev/fodycloud/internal/node"
)

// starter counts the apps started.
type starter struct {
	node.Runtime
	mu      sync.Mutex
	started []string
}

func (s *starter) Start(_ context.Context, app string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, app)
	if app == "broken" {
		return false, errors.New("no such container")
	}
	return true, nil
}

func (s *starter) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.started)
}

// With the control plane down, the agent wakes the apps it published as
// wakeable, once each, shows its own page, and reports them once the
// control plane is back. Other hosts get the "can't be reached" answer.
func TestWakeLocallyWhenControlPlaneDown(t *testing.T) {
	var mu sync.Mutex
	var up bool
	var reported []string
	h := &Hub{Log: slog.New(slog.DiscardHandler),
		Auth: func(context.Context, string) (string, error) { return "cm-1", nil },
		Wake: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "control plane's wake page") //nolint:errcheck
		}),
		Wakeable: func(_ context.Context, node string) (map[string]string, error) {
			return map[string]string{"shop.apps.fodycloud.example": "shop", "shop.example.org": "shop",
				"broken.apps.fodycloud.example": "broken"}, nil
		},
		Woken: func(_ context.Context, node string, apps []string) error {
			mu.Lock()
			defer mu.Unlock()
			reported = append(reported, apps...)
			return nil
		},
	}
	hub := h.Handler()
	// The control plane's server: its Traefik answers 502 while the
	// control plane is down.
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ok := up
		mu.Unlock()
		if !ok {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		hub.ServeHTTP(w, r)
	}))
	t.Cleanup(cp.Close)
	rt := &starter{}
	a := &Agent{URL: cp.URL, Token: "fcn_good", Runtime: rt, Log: slog.New(slog.DiscardHandler)}
	srv := httptest.NewServer(a.WakeHandler())
	t.Cleanup(srv.Close)
	visit := func(host string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	sync := func() { a.syncWakesOnce(t.Context()) } //nolint:errcheck // fails while down, by design

	mu.Lock()
	up = true
	mu.Unlock()
	if _, body := visit("shop.apps.fodycloud.example"); body != "control plane's wake page" {
		t.Fatalf("with the control plane up: %q, want its page", body)
	}
	sync()
	mu.Lock()
	up = false
	mu.Unlock()

	code, body := visit("Shop.Example.Org:443")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "<h1>This app is waking up</h1>") {
		t.Fatalf("custom domain with the control plane down: %d %q", code, body)
	}
	if _, body := visit("shop.apps.fodycloud.example"); !strings.Contains(body, "<h1>This app is waking up</h1>") {
		t.Errorf("a second visitor: %q", body)
	}
	if _, body := visit("other.apps.fodycloud.example"); !strings.Contains(body, "can't be reached") {
		t.Errorf("an app not on the list: %q", body)
	}
	if _, body := visit("broken.apps.fodycloud.example"); !strings.Contains(body, "can't be reached") {
		t.Errorf("an app that fails to start: %q", body)
	}
	if got := rt.list(); !slices.Equal(got, []string{"shop", "broken"}) {
		t.Errorf("started %v, want shop once, and broken", got)
	}
	sync() // still down: nothing reported, nothing lost
	mu.Lock()
	up = true
	mu.Unlock()
	sync()
	mu.Lock()
	got := slices.Clone(reported)
	mu.Unlock()
	if !slices.Equal(got, []string{"shop"}) {
		t.Errorf("reported %v, want [shop]", got)
	}
	if len(a.wokenApps()) != 0 {
		t.Errorf("still to report: %v", a.wokenApps())
	}
}
