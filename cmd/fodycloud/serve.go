// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/fodydev/fodycloud/internal/api"
	"github.com/fodydev/fodycloud/internal/appsdns"
	"github.com/fodydev/fodycloud/internal/fsutil"
	"github.com/fodydev/fodycloud/internal/mcpserver"
	"github.com/fodydev/fodycloud/internal/monitor"
	"github.com/fodydev/fodycloud/internal/nodeapi"
	"github.com/fodydev/fodycloud/internal/oauth"
	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/ratelimit"
	"github.com/fodydev/fodycloud/internal/reqlog"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
	"github.com/fodydev/fodycloud/internal/web"
	"github.com/fodydev/fodycloud/internal/worker"
)

func serve(ctx context.Context, log *slog.Logger) error {
	return withApp(ctx, log, func(a *app) error {
		mainLog := log.With("component", "main")
		if err := os.MkdirAll(a.cfg.WorkDir, 0o700); err != nil {
			return err
		}
		w := &worker.Worker{Svc: a.svc, Runtime: a.local, Node: a.cfg.NodeName, Concurrency: a.cfg.BuildConcurrency,
			BuildTimeout: a.cfg.BuildTimeout, MoveTimeout: a.cfg.MoveTimeout, Log: log.With("component", "worker")}
		// The builder's first start pulls the BuildKit image, which can take
		// minutes on a slow link: the sites must not wait for it (the
		// container's health check would fail), only the builds.
		go func() {
			if err := a.local.Builder.EnsureBuilder(ctx); err != nil {
				mainLog.Error("buildx builder not ready (builds will fail until it is)", "err", err)
			}
			w.Run(ctx)
		}()
		go w.RunExpiry(ctx, 10*time.Minute)
		go w.RunHeartbeat(ctx, Version, 15*time.Second)
		// The other servers' jobs: run here, executed there by their agent.
		for _, n := range a.nodes {
			rw := &worker.Worker{Svc: a.svc, Runtime: a.hub.Runtime(n.Name), Node: n.Name,
				Concurrency: cmp.Or(n.BuildConcurrency, 2), BuildTimeout: a.cfg.BuildTimeout, MoveTimeout: a.cfg.MoveTimeout, Log: log.With("component", "worker")}
			go rw.Run(ctx)
			mainLog.Info("server", "node", n.Name, "region", n.Region)
		}
		go a.mail.Run(ctx)
		if a.cfg.DNSZoneFile != "" {
			go writeZone(ctx, a, log.With("component", "zone"))
		}
		go recordHealth(ctx, a.svc, a.cfg.NodeName, healthConfig(a.cfg, a.local), log.With("component", "health"))
		go a.svc.RunStatus(ctx)
		go a.svc.RunPolicyNotices(ctx)
		go a.svc.RunCerts(ctx, 30*time.Second)
		if a.cfg.TraefikDir != "" {
			go writeTLS(ctx, a, log.With("component", "tls"))
		}
		// This server's latency probe and status page copy (wake.yml's
		// file-provider names), with the apps DNS.
		var pingHost, statusHost string
		if a.svc.AppsDNS {
			pingHost = a.svc.PingHost(a.cfg.NodeName)
			if a.cfg.StatusPage {
				statusHost = a.svc.StatusCopyHost(a.cfg.NodeName)
			}
		}
		if r := certRetrier(a.cfg, log, pingHost, statusHost); r != nil {
			go r.Run(ctx)
		}
		mon := &monitor.Monitor{Svc: a.svc, Log: log.With("component", "monitor"), CPUMinutes: a.cfg.AbuseCPUMinutes,
			AbandonInterval: a.cfg.AbandonCheckInterval, BandwidthInterval: a.cfg.BandwidthCheckInterval}
		go mon.Run(ctx)
		mainLog.Info("email", "delivery", a.mail.Enabled(), "verification_required", a.cfg.RequireVerification)

		tokenLimiter := ratelimit.New(120, time.Minute) // per user, shared by the API and MCP
		// The source of this version (AGPL-3.0): <domain>/source, /v1/about, MCP server info.
		sourcePage := sites.For(a.cfg.BaseDomain).URL(sites.Home, "/source")
		apiH := &api.API{Svc: a.svc, Auth: a.auth, Log: log.With("component", "api"), TokenLimiter: tokenLimiter, About: api.About{
			Name: "FodyCloud", Version: Version, License: "AGPL-3.0-or-later", Source: sourcePage, Repository: a.cfg.SourceURL}}
		forges, err := oauth.NewRegistry(a.cfg.OAuth)
		if err != nil {
			return err
		}
		for _, p := range forges.List() {
			mainLog.Info("sign-in with a forge enabled", "provider", p.Name, "issuer", p.Issuer)
		}
		webH := &web.Web{Svc: a.svc, Auth: a.auth, API: apiH, Forges: forges, Log: log.With("component", "web"), BaseDomain: a.cfg.BaseDomain, SecureCookies: a.cfg.SecureCookies,
			Operator: a.cfg.Operator, Version: Version, SourceURL: a.cfg.SourceURL, SourceArchive: a.cfg.SourceArchive,
			LoginLimiter: ratelimit.New(10, time.Minute), SignupLimiter: ratelimit.New(a.cfg.SignupPerHour, time.Hour),
			WakeLimiter: ratelimit.New(30, time.Minute), Lockout: ratelimit.NewLockout(5, 15*time.Minute)}
		webH.PingHost, webH.StatusCopyHost, webH.StatusPage = pingHost, statusHost, a.cfg.StatusPage
		if err := webH.Init(); err != nil {
			return err
		}
		mcpH := &mcpserver.Server{Svc: a.svc, Auth: a.auth, Log: log.With("component", "mcp"), Version: Version, SourcePage: sourcePage, TokenLimiter: tokenLimiter}

		// Each host has one role (internal/sites): home, dashboard, admin, docs,
		// api, mcp, and <app>.apps.<domain> when no app container serves it.
		var nodesH http.Handler
		if len(a.nodes) > 0 {
			a.hub.Zone = a.svc.AppsZone
			a.hub.Wake = webH.ForwardedAppHost()
			a.hub.Wakeable, a.hub.Woken = a.svc.LocalWakes, a.svc.ReportLocalWakes
			a.hub.Health = a.svc.RecordHealth
			a.hub.Notify = a.svc.NotifyAdmins
			a.hub.TLS = a.svc.ServerTLS
			if a.cfg.StatusPage {
				a.hub.Status = a.svc.Status
			}
			nodesH = a.hub.Handler()
			go func() { // the admin CLI's operations on the nodes' apps
				if err := a.hub.ServeRelay(ctx, nodeapi.RelaySocket); err != nil {
					mainLog.Error("admin CLI relay", "err", err)
				}
			}()
		}
		sitesH := webH.Root(apiH.Handler(), mcpH.Handler(), nodesH)
		root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" {
				if err := a.pool.Ping(r.Context()); err != nil {
					http.Error(w, "database unavailable", http.StatusServiceUnavailable)
					return
				}
				w.Write([]byte("ok")) //nolint:errcheck
				return
			}
			sitesH.ServeHTTP(w, r)
		})
		srv := &http.Server{
			Addr: a.cfg.ListenAddr, Handler: reqlog.Middleware(log.With("component", "http"), securityHeaders(root, a.cfg.AppsDomain())),
			ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		}
		srv.RegisterOnShutdown(api.StopStreams) // live log streams would hold the shutdown
		go func() {
			<-ctx.Done()
			shut, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			srv.Shutdown(shut) //nolint:errcheck
		}()
		mainLog.Info("fodycloud control plane listening", "addr", a.cfg.ListenAddr, "version", Version, "domain", a.cfg.BaseDomain)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
}

// securityHeaders sets the headers of every page. The CSP lets the
// dashboard time the servers' latency probes (https://<node>.ping.<apps>/).
func securityHeaders(h http.Handler, appsDomain string) http.Handler {
	csp := "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self' https://*.ping." + appsDomain + "; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Content-Security-Policy", csp)
		h.ServeHTTP(w, r)
	})
}

// writeTLS keeps this server's Traefik file of the apps' custom domains
// and certificates up to date (service.ServerTLS); the agents fetch theirs.
func writeTLS(ctx context.Context, a *app, log *slog.Logger) {
	etag := ""
	path := filepath.Join(a.cfg.TraefikDir, service.TLSFile)
	periodic.Every(ctx, zoneEvery, periodic.Logged(log, "Traefik TLS file", func(ctx context.Context) error {
		b, tag, err := a.svc.ServerTLS(ctx, a.cfg.NodeName, "control-plane@docker")
		if err != nil || tag == etag {
			return err
		}
		if err := fsutil.WriteFileAtomic(path, b, 0o600); err != nil {
			return err
		}
		etag = tag
		log.Info("Traefik TLS file updated", "etag", tag)
		return nil
	}))
}

// zoneEvery is how often the control plane rewrites its server's zone
// file (when it changed).
const zoneEvery = 10 * time.Second

// writeZone keeps this server's apps DNS zone file up to date: the other
// servers' agents get the same records from the node API.
func writeZone(ctx context.Context, a *app, log *slog.Logger) {
	serial := ""
	if z, err := appsdns.ReadZone(a.cfg.DNSZoneFile); err == nil {
		serial = z.Serial
	}
	periodic.Every(ctx, zoneEvery, periodic.Logged(log, "apps DNS zone", func(ctx context.Context) error {
		recs, err := a.svc.AppsZone(ctx)
		if err != nil {
			return err
		}
		z := appsdns.NewZone(recs)
		if z.Serial == serial {
			return nil
		}
		if err := appsdns.WriteZone(a.cfg.DNSZoneFile, z); err != nil {
			return err
		}
		serial = z.Serial
		log.Info("apps DNS: zone updated", "records", len(recs), "serial", serial)
		return nil
	}))
}
