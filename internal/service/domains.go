// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/auth"
)

var hostnameRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// DomainStatus describes a custom domain.
type DomainStatus struct {
	Hostname     string `json:"hostname"`
	Verified     bool   `json:"verified"`
	Instructions string `json:"instructions"`
	// HTTPS, once verified: active, pending (served over HTTP meanwhile),
	// or off (the platform has no certificate authority).
	HTTPSStatus
}

// AddDomain attaches a custom domain, within the plan's max_custom_domains
// per app.
func (s *Service) AddDomain(ctx context.Context, u *auth.User, name, host string) (*DomainStatus, error) {
	if err := requireWrite(u); err != nil {
		return nil, err
	}
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	info, err := s.PlanInfo(ctx, u)
	if err != nil {
		return nil, err
	}
	if info.Limits.MaxCustomDomains <= 0 {
		return nil, &QuotaError{Msg: fmt.Sprintf("custom domains are not included in the %s plan", info.Plan)}
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if !hostnameRe.MatchString(host) || len(host) > 253 {
		return nil, invalid("invalid hostname")
	}
	base := strings.TrimPrefix(s.Deployer.AppsDomain, "apps.")
	if host == base || strings.HasSuffix(host, "."+base) {
		return nil, invalid("subdomains of %s cannot be used as custom domains", base)
	}
	// Count and insert under a lock on the app, so two requests can't both
	// take the last free slot.
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM domains WHERE app_id=(SELECT id FROM apps WHERE id=$1 FOR UPDATE)`, a.ID).Scan(&count); err != nil {
		return nil, err
	}
	if err := domainLimit(info.Plan, info.Limits.MaxCustomDomains, count); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO domains(app_id, hostname) VALUES ($1,$2) ON CONFLICT (hostname) DO NOTHING`, a.ID, host)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, invalid("%s is already attached to an app", host)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.DomainStatus(ctx, u, name, host)
}

// domainLimit refuses a new domain when the app already has the plan's
// maximum.
func domainLimit(plan string, max, count int) error {
	if count >= max {
		return &QuotaError{Msg: fmt.Sprintf("the %s plan allows %d custom domains per app; remove one first", plan, max)}
	}
	return nil
}

// RemoveDomain detaches a custom domain from an app; its route and
// certificate leave the servers' Traefik with the next sync (ServerTLS).
func (s *Service) RemoveDomain(ctx context.Context, u *auth.User, name, host string) error {
	if err := requireWrite(u); err != nil {
		return err
	}
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return err
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	tag, err := s.DB.Exec(ctx, `DELETE FROM domains WHERE app_id=$1 AND hostname=$2`, a.ID, host)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DomainStatus checks DNS for a custom domain. Once it points to FodyCloud
// it's verified: the servers' Traefik route it within seconds (ServerTLS),
// over HTTP until the certificate queue gets its certificate (certs.go).
func (s *Service) DomainStatus(ctx context.Context, u *auth.User, name, host string) (*DomainStatus, error) {
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	var id int64
	var verified bool
	err = s.DB.QueryRow(ctx, `SELECT id, verified FROM domains WHERE app_id=$1 AND hostname=$2`, a.ID, host).Scan(&id, &verified)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	target := s.Deployer.Hostname(a.Name)
	st := &DomainStatus{Hostname: host, Verified: verified,
		Instructions: fmt.Sprintf("Create a CNAME record %s → %s", host, target)}
	// An apex domain can't be a CNAME: it points to the IP of the app's server.
	ip := s.appNodeIP(ctx, a.ID)
	if ip != "" {
		st.Instructions += fmt.Sprintf(" (or an A record %s → %s for an apex domain)", host, ip)
	}
	if !verified && s.pointsHere(ctx, host, target, ip) {
		if _, err := s.DB.Exec(ctx, `UPDATE domains SET verified=true WHERE id=$1`, id); err != nil {
			return nil, err
		}
		st.Verified = true
		if err := s.queueCerts(ctx); err != nil {
			return nil, err
		}
		s.KickCerts()
	}
	if st.Verified {
		if st.HTTPSStatus, err = s.httpsStatus(ctx, id); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func (s *Service) pointsHere(ctx context.Context, host, target, ip string) bool {
	if s.pointsHereHook != nil {
		return s.pointsHereHook(host)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var r net.Resolver
	if cname, err := r.LookupCNAME(ctx, host); err == nil && strings.TrimSuffix(cname, ".") == target {
		return true
	}
	if ip == "" {
		return false
	}
	ips, err := r.LookupHost(ctx, host)
	return err == nil && slices.Contains(ips, ip)
}

// AppDomain is a custom domain of an app, as its page lists it.
type AppDomain struct {
	Hostname string `json:"hostname"`
	Verified bool   `json:"verified"`
	HTTPS    string `json:"https,omitempty"` // once verified: HTTPSActive, HTTPSPending or HTTPSOff
	// URL is where visitors reach it: http:// while HTTPS is pending.
	URL string `json:"url"`
}

func (s *Service) decorateDomains(ctx context.Context, a *App) error {
	rows, err := s.DB.Query(ctx, `SELECT d.hostname, d.verified,
			COALESCE(c.status = 'issued' AND c.not_after > now(), false)
		FROM domains d LEFT JOIN certificates c ON c.domain_id = d.id
		WHERE d.app_id = $1 ORDER BY d.hostname`, a.ID)
	if err != nil {
		return err
	}
	a.Domains, a.DomainStates = []string{}, []AppDomain{}
	var d AppDomain
	var valid bool
	_, err = pgx.ForEachRow(rows, []any{&d.Hostname, &d.Verified, &valid}, func() error {
		d.HTTPS, d.URL = "", "https://"+d.Hostname
		if d.Verified {
			switch {
			case !s.CertsEnabled():
				d.HTTPS = HTTPSOff
			case valid:
				d.HTTPS = HTTPSActive
			default:
				d.HTTPS, d.URL = HTTPSPending, "http://"+d.Hostname
			}
		}
		a.Domains = append(a.Domains, d.Hostname)
		a.DomainStates = append(a.DomainStates, d)
		return nil
	})
	return err
}

// CustomDomainApp is the app of a verified custom domain (its wake page).
func (s *Service) CustomDomainApp(ctx context.Context, host string) (string, error) {
	var app string
	err := s.DB.QueryRow(ctx, `SELECT a.name FROM domains d JOIN apps a ON a.id = d.app_id
		WHERE d.hostname = $1 AND d.verified`, strings.TrimSuffix(strings.ToLower(host), ".")).Scan(&app)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return app, err
}
