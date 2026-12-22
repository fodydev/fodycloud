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
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/appsdns"
	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/ratelimit"
	"github.com/fodydev/fodycloud/internal/reqlog"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// The apps' DNS and the wake page on nodes.
//
// Every server answers DNS for apps.<domain> (internal/appsdns) from a zone
// file: the agent keeps its copy up to date from GET /v1/zone.
//
// Visitors of a sleeping, stopped or unknown app reach its node's Traefik,
// whose catch-all sends them to the agent (WakeHandler). The agent forwards
// the request to the control plane (/v1/wake/…, with its token), which
// serves the wake page as on its own server: waking, its rate limit and the
// "offline" pages are the same everywhere.

// Headers of a forwarded wake request.
const (
	WakeHostHeader = "X-FC-Wake-Host" // the app host the visitor asked for
	ClientIPHeader = "X-FC-Client-IP" // the visitor's IP, as the node's Traefik saw it
)

// zoneEvery is how often an agent asks for the zone.
const zoneEvery = 15 * time.Second

// maxZone bounds the zone's size (about 300 000 apps).
const maxZone = 32 << 20

func (h *Hub) zone(w http.ResponseWriter, r *http.Request, node string) {
	recs, err := h.Zone(r.Context())
	if err != nil {
		h.Log.Error("apps DNS zone", "err", err)
		http.Error(w, "zone unavailable", http.StatusServiceUnavailable)
		return
	}
	z := appsdns.NewZone(recs)
	h.mu.Lock()
	h.zones.seen(node, z.Serial, strings.Trim(r.Header.Get("If-None-Match"), `"`), time.Now())
	h.mu.Unlock()
	serveWithETag(w, r, zoneETag(z.Serial), z)
}

// zoneCopies follows what the agents' copies of the zone hold, from the
// serial each one says it has (If-None-Match): a moved app's name must
// point to its new server on every server before it starts there.
type zoneCopies struct {
	current map[string]time.Time // serial → the last time it was the zone
	fresh   map[string]time.Time // node → its copy is the zone as of then
}

// zoneMemory is how long a serial is remembered.
const zoneMemory = time.Hour

// seen records an agent's request: its copy is serial have, the zone now
// is serial cur.
func (z *zoneCopies) seen(node, cur, have string, now time.Time) {
	if z.current == nil {
		z.current, z.fresh = map[string]time.Time{}, map[string]time.Time{}
	}
	if _, ok := z.current[cur]; !ok {
		for s, t := range z.current {
			if now.Sub(t) > zoneMemory {
				delete(z.current, s)
			}
		}
	}
	z.current[cur] = now
	if t, ok := z.current[have]; ok && t.After(z.fresh[node]) {
		z.fresh[node] = t
	}
}

// ZoneCopies returns, for each agent that asked for the zone since the
// control plane started, the time its copy of the zone was current at.
// Polls returns each agent's last long poll (since this process started).
func (h *Hub) Polls() map[string]time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.polled)
}

func (h *Hub) ZoneCopies() map[string]time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]time.Time, len(h.zones.fresh))
	for n, t := range h.zones.fresh {
		out[n] = t
	}
	return out
}

func zoneETag(serial string) string { return `"` + serial + `"` }

// wake serves a visitor's request forwarded by an agent: the original host
// and client IP are put back, then Hub.Wake answers as for a visit here.
func (h *Hub) wake(w http.ResponseWriter, r *http.Request, _ string) {
	host := r.Header.Get(WakeHostHeader)
	if host == "" {
		http.Error(w, "missing "+WakeHostHeader, http.StatusBadRequest)
		return
	}
	in := r.Clone(r.Context())
	in.Host = host
	in.URL.Path = strings.TrimPrefix(r.URL.Path, "/v1/wake")
	if in.URL.Path == "" {
		in.URL.Path = "/"
	}
	in.URL.RawPath = ""
	in.RequestURI = in.URL.RequestURI()
	in.Header.Del("X-Forwarded-For") // the node's own address, appended by our Traefik
	if ip := r.Header.Get(ClientIPHeader); net.ParseIP(ip) != nil {
		in.Header.Set("X-Forwarded-For", ip)
	}
	for _, k := range []string{"Authorization", WakeHostHeader, ClientIPHeader} {
		in.Header.Del(k)
	}
	w.Header().Set(HubHeader, "1")
	h.Wake.ServeHTTP(w, in)
}

// WakeHandler serves the visitors that the node's Traefik sends here (no app
// container serves their host) by forwarding them to the control plane.
// The node's latency probe (PingHost) and its copy of the status page
// (StatusHost) are answered here, not forwarded.
func (a *Agent) WakeHandler() http.Handler {
	fwd := a.wakeForwarder()
	ping := appsdns.PingHandler(a.PingOrigin)
	status := statuspage.Handler(a.statusSnapshot, statuspage.Options{Region: a.Region})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if appsdns.IsHost(r.Host, a.PingHost) {
			ping.ServeHTTP(w, r)
			return
		}
		if appsdns.IsHost(r.Host, a.StatusHost) {
			status.ServeHTTP(w, r)
			return
		}
		fwd.ServeHTTP(w, r)
	})
}

func (a *Agent) wakeForwarder() http.Handler {
	target, err := url.Parse(strings.TrimSuffix(a.URL, "/"))
	if err != nil || target.Host == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the agent has no control-plane URL", http.StatusBadGateway)
		})
	}
	var tr http.RoundTripper = http.DefaultTransport
	if a.HTTP != nil && a.HTTP.Transport != nil {
		tr = a.HTTP.Transport
	}
	return &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
			pr.Out.URL.Path = target.Path + "/v1/wake" + pr.In.URL.Path
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host
			// The app's cookies and credentials are none of the control
			// plane's business.
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Set("Authorization", "Bearer "+a.Token)
			pr.Out.Header.Set(WakeHostHeader, pr.In.Host)
			pr.Out.Header.Set(ClientIPHeader, ratelimit.ClientIP(pr.In))
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			// The control plane's server answered for it (its Traefik, with
			// the control plane down): as unreachable.
			if resp.Header.Get(HubHeader) == "" && resp.StatusCode >= 500 {
				return fmt.Errorf("control plane: %s", resp.Status)
			}
			resp.Header.Del(HubHeader)
			if resp.StatusCode < 500 || resp.Request == nil {
				return nil
			}
			reqlog.Expected(resp.Request.Context()) // the control plane's wake page
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			a.Log.Warn("wake page: control plane unreachable", "err", err)
			reqlog.Expected(r.Context()) // the line above says why
			// r is the request sent to the control plane: the visitor's
			// host is in its WakeHostHeader.
			if a.wakeLocally(r.Context(), r.Header.Get(WakeHostHeader)) {
				w.Header().Set("Retry-After", "5")
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, wakingPage) //nolint:errcheck
				return
			}
			w.Header().Set("Retry-After", "10")
			http.Error(w, "This app is waking up or offline, and the platform can't be reached right now. Try again in a minute.",
				http.StatusServiceUnavailable)
		},
	}
}

// syncZone keeps the zone file up to date until ctx is cancelled (on
// failure, the DNS keeps answering from the last one).
func (a *Agent) syncZone(ctx context.Context) {
	serial := ""
	if z, err := appsdns.ReadZone(a.ZoneFile); err == nil {
		serial = z.Serial
	}
	periodic.Every(ctx, zoneEvery, periodic.Logged(a.Log, "apps DNS zone", func(ctx context.Context) error {
		s, err := a.fetchZone(ctx, serial)
		if err == nil {
			serial = s
		}
		return err
	}))
}

// fetchZone writes the control plane's zone when it differs from serial,
// and returns the current serial.
func (a *Agent) fetchZone(ctx context.Context, serial string) (string, error) {
	etag := ""
	if serial != "" {
		etag = zoneETag(serial)
	}
	b, err := a.fetchIfChanged(ctx, "zone", "/v1/zone", etag, maxZone)
	if err != nil || b == nil {
		return serial, err
	}
	var z appsdns.Zone
	if err := json.Unmarshal(b, &z); err != nil {
		return serial, fmt.Errorf("zone: %w", err)
	}
	if err := appsdns.WriteZone(a.ZoneFile, z); err != nil {
		return serial, err
	}
	a.Log.Info("apps DNS: zone updated", "records", len(z.Records), "serial", z.Serial)
	return z.Serial, nil
}
