// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/appsdns"
)

func dnsHub(t *testing.T, zone func() map[string]string, wake http.Handler) *httptest.Server {
	t.Helper()
	h := &Hub{Log: slog.New(slog.DiscardHandler), Wake: wake,
		Auth: func(_ context.Context, tok string) (string, error) {
			if tok == "fcn_good" {
				return "cm-1", nil
			}
			return "", errors.New("bad token")
		},
		Zone: func(context.Context) (map[string]string, error) { return zone(), nil },
	}
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func TestZoneSync(t *testing.T) {
	var mu sync.Mutex
	recs := map[string]string{"shop": "203.0.113.12"}
	srv := dnsHub(t, func() map[string]string { mu.Lock(); defer mu.Unlock(); return maps.Clone(recs) }, nil)
	file := filepath.Join(t.TempDir(), "zone.json")
	a := &Agent{URL: srv.URL, Token: "fcn_good", ZoneFile: file, Log: slog.New(slog.DiscardHandler)}
	ctx := context.Background()

	serial, err := a.fetchZone(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	z, err := appsdns.ReadZone(file)
	if err != nil || z.Serial != serial || z.Records["shop"] != "203.0.113.12" {
		t.Fatalf("zone file %+v (%v), serial %s", z, err, serial)
	}
	// Unchanged: 304, and the file isn't rewritten.
	again, err := a.fetchZone(ctx, serial)
	if err != nil || again != serial {
		t.Fatalf("unchanged zone: serial %s, %v", again, err)
	}
	// A new app: the next fetch writes it.
	mu.Lock()
	recs["blog"] = "203.0.113.11"
	mu.Unlock()
	next, err := a.fetchZone(ctx, serial)
	if err != nil || next == serial {
		t.Fatalf("changed zone: serial %s → %s, %v", serial, next, err)
	}
	if z, _ := appsdns.ReadZone(file); z.Records["blog"] != "203.0.113.11" {
		t.Fatalf("the new record isn't in the file: %+v", z)
	}

	// Another node's token is refused; the file keeps its records.
	bad := &Agent{URL: srv.URL, Token: "fcn_bad", ZoneFile: file, Log: a.Log}
	if _, err := bad.fetchZone(ctx, ""); err == nil {
		t.Fatal("a wrong token got the zone")
	}
	if z, _ := appsdns.ReadZone(file); len(z.Records) != 2 {
		t.Fatalf("a refused fetch changed the file: %+v", z)
	}
}

// A visitor of an app host on a node reaches the control plane's wake page
// with the host and IP it came with, and without the app's cookies.
func TestWakeForwarding(t *testing.T) {
	type seen struct{ host, path, xff, cookie, auth string }
	got := make(chan seen, 1)
	wake := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.Host, r.URL.Path, r.Header.Get("X-Forwarded-For"), r.Header.Get("Cookie"), r.Header.Get("Authorization")}
		w.Header().Set("Set-Cookie", "x=1")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, "Waking up shop") //nolint:errcheck
	})
	srv := dnsHub(t, func() map[string]string { return nil }, wake)
	a := &Agent{URL: srv.URL, Token: "fcn_good", Log: slog.New(slog.DiscardHandler)}
	node := httptest.NewServer(a.WakeHandler()) // stands for the node's Traefik → agent
	t.Cleanup(node.Close)

	req, _ := http.NewRequest(http.MethodGet, node.URL+"/static/app.css", nil)
	req.Host = "shop.apps.fodycloud.example"
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 192.0.2.44") // the last hop is Traefik's peer
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("Authorization", "Bearer visitor")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || string(body) != "Waking up shop" {
		t.Fatalf("response %d %q, want the wake page", resp.StatusCode, body)
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Error("a cookie from the control plane reached the app's host")
	}
	s := <-got
	want := seen{host: "shop.apps.fodycloud.example", path: "/static/app.css", xff: "192.0.2.44"}
	if s != want {
		t.Fatalf("the wake handler saw %+v, want %+v", s, want)
	}

	// Without the node's token, nothing is served (and the handler above,
	// reached with it, is the positive control).
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/v1/wake/", nil)
	req.Header.Set(WakeHostHeader, "shop.apps.fodycloud.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a wake request without a token got %d, want 401", resp.StatusCode)
	}
}

// The node's latency probe is answered by the agent itself, for the
// dashboard only; other hosts still go to the control plane.
func TestPingAnsweredLocally(t *testing.T) {
	forwarded := make(chan string, 2)
	wake := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded <- r.Host
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	srv := dnsHub(t, func() map[string]string { return nil }, wake)
	a := &Agent{URL: srv.URL, Token: "fcn_good", Log: slog.New(slog.DiscardHandler),
		PingHost: "cm-1.ping.apps.fodycloud.example", PingOrigin: "https://dashboard.fodycloud.example"}
	node := httptest.NewServer(a.WakeHandler())
	t.Cleanup(node.Close)

	get := func(host string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, node.URL+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	resp := get("CM-1.ping.apps.fodycloud.example")
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "https://dashboard.fodycloud.example" ||
		resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("ping: %d %v", resp.StatusCode, resp.Header)
	}
	select {
	case h := <-forwarded:
		t.Fatalf("the ping was forwarded to the control plane (%s)", h)
	default:
	}
	// Another node's probe is not ours: it goes the app hosts' way (and
	// the control plane refuses it), which is also the positive control.
	if resp := get("et-1.ping.apps.fodycloud.example"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("another node's ping: %d", resp.StatusCode)
	}
	if h := <-forwarded; h != "et-1.ping.apps.fodycloud.example" {
		t.Fatalf("forwarded host %s", h)
	}
}

// The hub knows how current each agent's copy of the zone is, from the
// serial it says it has: a move waits for every copy.
func TestZoneCopies(t *testing.T) {
	var z zoneCopies
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	z.seen("cm-1", "A", "", at(0)) // first fetch: no copy yet
	if _, ok := z.fresh["cm-1"]; ok {
		t.Error("an agent with no copy counts as fresh")
	}
	z.seen("cm-1", "A", "A", at(15)) // unchanged: current now
	if got := z.fresh["cm-1"]; !got.Equal(at(15)) {
		t.Errorf("unchanged copy fresh at %v, want %v", got, at(15))
	}
	// The zone changes at 20 s (an app moves): cm-1 has A, current until 15 s.
	z.seen("et-1", "B", "A", at(20))
	if got := z.fresh["et-1"]; !got.Equal(at(15)) {
		t.Errorf("old copy fresh at %v, want %v (A's last time)", got, at(15))
	}
	z.seen("et-1", "B", "B", at(35))
	if got := z.fresh["et-1"]; !got.Equal(at(35)) {
		t.Errorf("new copy fresh at %v, want %v", got, at(35))
	}
	// A serial never served is ignored; freshness never goes back.
	z.seen("et-1", "B", "forged", at(50))
	z.seen("et-1", "B", "A", at(50))
	if got := z.fresh["et-1"]; !got.Equal(at(35)) {
		t.Errorf("fresh went back or a forged serial counted: %v, want %v", got, at(35))
	}
	// Old serials are forgotten after an hour.
	z.seen("cm-1", "C", "B", at(0).Add(2*time.Hour))
	if _, ok := z.current["A"]; ok {
		t.Error("an hour-old serial is remembered")
	}
}
