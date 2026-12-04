// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package certretry makes Traefik ask again for the certificates it lacks.
//
// Traefik requests a router's certificate once, when the router appears
// (and again only when its dynamic configuration changes): a request that
// fails (the server was restarting, the name's DNS pointed elsewhere) leaves
// the name with Traefik's default certificate until something changes on
// that server, possibly forever on a quiet one. The Retrier checks, on its
// own server, the names the platform controls (its apps' names, its own
// sites, its latency probe and status copy) with a TLS handshake to
// Traefik; when one has lacked a certificate for a while, it changes a
// file in Traefik's dynamic configuration directory, which makes Traefik
// request every certificate it lacks again. Students' custom domains never
// trigger it (their DNS is theirs to fix).
package certretry

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/dockercli"
)

// FileName is the file the Retrier changes in Traefik's dynamic directory.
const FileName = "fodycloud-cert-retry.yml"

// Retrier watches one server's certificates.
type Retrier struct {
	Docker *dockercli.Docker
	// Domain is the platform's base domain: only names under it count.
	Domain string
	// Names are this server's names routed by Traefik's file provider
	// (latency probe, status copy), checked with the containers' names.
	Names []string
	// TraefikAddr is Traefik's HTTPS entrypoint (default traefik:443).
	TraefikAddr string
	// Dir is Traefik's dynamic configuration directory, writable here.
	Dir string
	// Every is how often certificates are checked (default 5 min); After
	// is how long a name lacks its certificate before Traefik is asked
	// again, and the least time between two asks (default 15 min: a
	// failing request may take ~8 min to give up, and Let's Encrypt allows
	// 5 failed validations per name and hour).
	Every, After time.Duration
	Log          *slog.Logger

	// For tests.
	now     func() time.Time
	listed  func(ctx context.Context) ([]string, error)
	hasCert func(ctx context.Context, name string) bool

	missing   map[string]time.Time // name → first seen without a certificate
	lastNudge time.Time
}

// Run checks every r.Every until ctx is cancelled.
func (r *Retrier) Run(ctx context.Context) {
	t := time.NewTicker(or(r.Every, 5*time.Minute))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.Check(ctx)
		}
	}
}

// Check looks at every name once, and asks Traefik again when one has
// lacked its certificate for r.After; it reports whether it asked.
func (r *Retrier) Check(ctx context.Context) bool {
	now := r.clock()
	after := or(r.After, 15*time.Minute)
	names, err := r.names(ctx)
	if err != nil {
		r.Log.Warn("certificates: can't list this server's names", "err", err)
		return false
	}
	if r.missing == nil {
		r.missing = map[string]time.Time{}
	}
	var overdue []string
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
		if r.certOK(ctx, n) {
			delete(r.missing, n)
			continue
		}
		since, ok := r.missing[n]
		if !ok {
			r.missing[n] = now
			continue
		}
		if now.Sub(since) >= after {
			overdue = append(overdue, n)
		}
	}
	for n := range r.missing { // routers gone meanwhile
		if !seen[n] {
			delete(r.missing, n)
		}
	}
	if len(overdue) == 0 || (!r.lastNudge.IsZero() && now.Sub(r.lastNudge) < after) {
		return false
	}
	if err := r.nudge(now); err != nil {
		r.Log.Error("certificates: can't ask Traefik again", "err", err)
		return false
	}
	r.lastNudge = now
	r.Log.Warn("certificates missing: Traefik asked to request them again", "names", overdue)
	return true
}

// nudge rewrites FileName with a new value: an unused middleware, so the
// configuration differs (Traefik ignores an identical one) and nothing
// else changes. Written aside, then renamed (Traefik reads only .yml,
// .yaml and .toml files).
func (r *Retrier) nudge(now time.Time) error {
	body := fmt.Sprintf(`# Written by FodyCloud (internal/certretry): changing this value makes
# Traefik request again the certificates it lacks. Nothing uses it.
http:
  middlewares:
    fodycloud-cert-retry:
      headers:
        customResponseHeaders:
          X-Fodycloud-Cert-Retry: %q
`, now.UTC().Format(time.RFC3339Nano))
	tmp := filepath.Join(r.Dir, "."+FileName+".tmp")
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.Dir, FileName))
}

func (r *Retrier) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Retrier) names(ctx context.Context) ([]string, error) {
	var names []string
	if r.listed != nil {
		var err error
		if names, err = r.listed(ctx); err != nil {
			return nil, err
		}
	} else {
		var err error
		if names, err = r.containerNames(ctx); err != nil {
			return nil, err
		}
	}
	names = append(names, r.Names...)
	var out []string
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n != "" && (n == r.Domain || strings.HasSuffix(n, "."+r.Domain)) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out, nil
}

// containerNames lists the hosts of the routers with a certificate
// resolver, on the running containers Traefik routes to (healthy, or
// without a health check: Traefik ignores the others).
func (r *Retrier) containerNames(ctx context.Context) ([]string, error) {
	ids, err := r.Docker.Run(ctx, "ps", "-q", "--filter", "status=running", "--filter", "label=traefik.enable=true")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(ids) == "" {
		return nil, nil
	}
	out, err := r.Docker.Run(ctx, append([]string{"inspect", "--format",
		`{"health":{{if .State.Health}}{{json .State.Health.Status}}{{else}}""{{end}},"labels":{{json .Config.Labels}}}`},
		dockercli.Lines(ids)...)...)
	if err != nil {
		return nil, err
	}
	return hostsOf(out), nil
}

var hostRe = regexp.MustCompile("Host\\(`([^`]+)`\\)")

// hostsOf parses docker inspect's lines (containerNames' format).
func hostsOf(inspect string) []string {
	var hosts []string
	for _, line := range dockercli.Lines(inspect) {
		var c struct {
			Health string            `json:"health"`
			Labels map[string]string `json:"labels"`
		}
		if json.Unmarshal([]byte(line), &c) != nil || (c.Health != "" && c.Health != "healthy") {
			continue
		}
		for k, v := range c.Labels {
			router, ok := strings.CutSuffix(k, ".tls.certresolver")
			if !ok || v == "" || !strings.HasPrefix(router, "traefik.http.routers.") {
				continue
			}
			for _, m := range hostRe.FindAllStringSubmatch(c.Labels[router+".rule"], -1) {
				hosts = append(hosts, m[1])
			}
		}
	}
	return hosts
}

// certOK reports whether Traefik serves a valid certificate for name (and
// not its default one).
func (r *Retrier) certOK(ctx context.Context, name string) bool {
	if r.hasCert != nil {
		return r.hasCert(ctx, name)
	}
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config: &tls.Config{ServerName: name, InsecureSkipVerify: true}} //nolint:gosec // the chain isn't checked here, only which certificate Traefik has
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := d.DialContext(ctx, "tcp", or(r.TraefikAddr, "traefik:443"))
	if err != nil {
		return true // Traefik unreachable: nothing to ask it
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	return len(certs) > 0 && certs[0].VerifyHostname(name) == nil && r.clock().Before(certs[0].NotAfter)
}

func or[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}
