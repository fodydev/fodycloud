// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/fodydev/fodycloud/internal/reqlog"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
)

// appHostHandler answers <app>.apps.<domain> when no app container serves
// it (Traefik's low-priority catch-all): the wake page and its assets.
func (w *Web) appHostHandler() http.Handler {
	static := w.staticHandler()
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/static/") {
			static.ServeHTTP(rw, r)
			return
		}
		w.ServeWake(rw, r)
	})
}

// ForwardedAppHost serves the visitors of app hosts that a node's agent
// forwards (nodeapi): as appHostHandler, for app hosts and custom domains,
// and the ACME challenges of custom domains (any host).
func (w *Web) ForwardedAppHost() http.Handler {
	h := w.appHostHandler()
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if w.serveChallenge(rw, r) {
			return
		}
		if site := w.sites.Of(r.Host); site != sites.App && site != sites.Unknown {
			http.Error(rw, "not an app host", http.StatusBadRequest)
			return
		}
		h.ServeHTTP(rw, r)
	})
}

// isCustomDomain reports whether r is for a verified custom domain.
func (w *Web) isCustomDomain(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	// Custom domains are never under the platform's (AddDomain).
	if w.Svc == nil || w.Svc.DB == nil || net.ParseIP(host) != nil || !strings.Contains(host, ".") ||
		host == w.BaseDomain || strings.HasSuffix(host, "."+w.BaseDomain) {
		return false
	}
	_, err = w.Svc.CustomDomainApp(r.Context(), host)
	return err == nil
}

// serveChallenge answers an ACME HTTP-01 challenge of the certificate queue
// (service/certs.go), and reports whether r was one. Every server's Traefik
// sends /.well-known/acme-challenge/ here, on any host, over HTTP.
func (w *Web) serveChallenge(rw http.ResponseWriter, r *http.Request) bool {
	token, ok := strings.CutPrefix(r.URL.Path, service.ChallengePath)
	if !ok {
		return false
	}
	rw.Header().Set("Cache-Control", "no-store")
	ka := w.Svc.Challenge(token)
	if ka == "" || r.Method != http.MethodGet {
		http.NotFound(rw, r)
		return true
	}
	rw.Header().Set("Content-Type", "text/plain")
	rw.Write([]byte(ka)) //nolint:errcheck
	return true
}

// ServeWake handles requests for <app>.apps.<domain> that reach the control
// plane: Traefik routes them here (low-priority catch-all) only when no app
// container serves the host, i.e. the app is sleeping, stopped or unknown.
func (w *Web) ServeWake(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Cache-Control", "no-store")
	if w.limited(w.WakeLimiter, "wake", rw, r) {
		return
	}
	host := strings.ToLower(r.Host)
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	name, _, _ := strings.Cut(host, ".")
	var status string
	var err error
	if w.sites.Of(host) != sites.App { // a custom domain of a sleeping app
		name, err = w.Svc.CustomDomainApp(r.Context(), host)
	}
	if err == nil {
		status, err = w.Svc.WakeApp(r.Context(), name)
	}
	data := map[string]string{"App": name, "Status": status}
	switch {
	case errors.Is(err, service.ErrNotFound):
		rw.WriteHeader(http.StatusNotFound)
		w.renderBare(rw, "wake", "No app here", data)
	case err != nil:
		w.Log.Error("wake app", "app", name, "err", err)
		rw.WriteHeader(http.StatusServiceUnavailable)
		w.renderBare(rw, "wake", "Try again", data)
	case status == "moving":
		reqlog.Expected(r.Context()) // the wake pages' 503s are answers, not errors
		rw.Header().Set("Retry-After", "10")
		rw.WriteHeader(http.StatusServiceUnavailable)
		w.renderBare(rw, "wake", name+" is moving", data)
	case status == "waking" || status == "running" || status == "building":
		// 503 + Retry-After tells clients and crawlers the app is coming back.
		reqlog.Expected(r.Context())
		rw.Header().Set("Retry-After", "3")
		rw.WriteHeader(http.StatusServiceUnavailable)
		data["Status"] = "waking"
		w.renderBare(rw, "wake", "Waking up "+name, data)
	default: // stopped or failed
		reqlog.Expected(r.Context())
		rw.WriteHeader(http.StatusServiceUnavailable)
		w.renderBare(rw, "wake", name+" is offline", data)
	}
}

func (w *Web) renderBare(rw http.ResponseWriter, name, title string, data any) {
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := w.pages[name].ExecuteTemplate(rw, "layout.html", page{Title: title, BaseDomain: w.BaseDomain, Data: data, sites: w.sites}); err != nil {
		w.Log.Error("render", "page", name, "err", err)
	}
}
