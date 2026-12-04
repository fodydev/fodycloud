// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/appsdns"
	"github.com/fodydev/fodycloud/internal/ratelimit"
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

// ZoneEvery is how often an agent asks for the zone.
var ZoneEvery = 15 * time.Second

func (h *Hub) zone(w http.ResponseWriter, r *http.Request, _ string) {
	recs, err := h.Zone(r.Context())
	if err != nil {
		h.Log.Error("apps DNS zone", "err", err)
		http.Error(w, "zone unavailable", http.StatusServiceUnavailable)
		return
	}
	z := appsdns.NewZone(recs)
	etag := `"` + z.Serial + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, z)
}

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
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			a.Log.Warn("wake page: control plane unreachable", "err", err)
			w.Header().Set("Retry-After", "10")
			http.Error(w, "This app is waking up or offline, and the platform can't be reached right now. Try again in a minute.",
				http.StatusServiceUnavailable)
		},
	}
}

// syncZone keeps the zone file up to date until ctx is cancelled.
func (a *Agent) syncZone(ctx context.Context) {
	serial := ""
	if z, err := appsdns.ReadZone(a.ZoneFile); err == nil {
		serial = z.Serial
	}
	failing := false
	for ctx.Err() == nil {
		s, err := a.fetchZone(ctx, serial)
		switch {
		case err != nil && !failing && ctx.Err() == nil:
			a.Log.Warn("apps DNS: can't update the zone (the DNS keeps its records)", "err", err)
			failing = true
		case err == nil:
			if failing {
				a.Log.Info("apps DNS: zone updates work again")
			}
			failing, serial = false, s
		}
		sleep(ctx, ZoneEvery)
	}
}

// fetchZone writes the control plane's zone when it differs from serial,
// and returns the current serial.
func (a *Agent) fetchZone(ctx context.Context, serial string) (string, error) {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, strings.TrimSuffix(a.URL, "/")+"/v1/zone", nil)
	if err != nil {
		return serial, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if serial != "" {
		req.Header.Set("If-None-Match", `"`+serial+`"`)
	}
	c := a.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return serial, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return serial, nil
	case http.StatusOK:
	default:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return serial, fmt.Errorf("zone: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var z appsdns.Zone
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&z); err != nil {
		return serial, fmt.Errorf("zone: %w", err)
	}
	if err := appsdns.WriteZone(a.ZoneFile, z); err != nil {
		return serial, err
	}
	a.Log.Info("apps DNS: zone updated", "records", len(z.Records), "serial", z.Serial)
	return z.Serial, nil
}
