// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/publicsuffix"

	"github.com/fodydev/fodycloud/internal/acme"
	"github.com/fodydev/fodycloud/internal/appsdns"
)

// The control plane gets the apps' certificates itself (internal/acme),
// through one queue, the certificates table:
//
//   - the wildcard of the apps' names (*.apps.<domain>, and the ping and
//     status names of the servers), through DNS-01 answered by the apps
//     DNS, when every server answers it (AppsDNS);
//   - each verified custom domain, through HTTP-01, answered here: every
//     server's Traefik sends /.well-known/acme-challenge/ to the control
//     plane (agents forward it like a wake request).
//
// A row is due at next_attempt_at, for its first certificate or its
// renewal. The queue stays under the CA's limits (CertLimits), counting its
// own orders (acme_orders), and waits as long as the CA says when it refuses
// one all the same. A custom domain without a certificate is served over
// HTTP meanwhile (ServerTLS), and its owner gets an email once it's issued.
// Certificates and routes reach every server's Traefik as one file
// (ServerTLS): the control plane writes its own, agents fetch theirs.

// CertConfig turns the certificate queue on.
type CertConfig struct {
	ACME   acme.Config // Directory "" = off: Traefik's resolvers only
	Limits CertLimits
}

// CertLimits keeps the queue under the CA's rate limits (Let's Encrypt:
// 300 new orders per account per 3 hours, 50 certificates per registered
// domain per week), with a margin for the platform's own sites, which
// Traefik gets with the same account limits.
type CertLimits struct {
	OrdersPer3h         int // default 250
	CertsPerDomainWeek  int // default 45
	FailedRetryMax      time.Duration
	RateLimitedFallback time.Duration // when the CA doesn't say how long
}

func (l CertLimits) withDefaults() CertLimits {
	if l.OrdersPer3h <= 0 {
		l.OrdersPer3h = 250
	}
	if l.CertsPerDomainWeek <= 0 {
		l.CertsPerDomainWeek = 45
	}
	if l.FailedRetryMax <= 0 {
		l.FailedRetryMax = 24 * time.Hour
	}
	if l.RateLimitedFallback <= 0 {
		l.RateLimitedFallback = time.Hour
	}
	return l
}

// Issuer gets certificates: internal/acme, or a fake in tests.
type Issuer interface {
	ObtainDNS(ctx context.Context, names []string) (*acme.Cert, error)
	ObtainHTTP(ctx context.Context, names []string) (*acme.Cert, error)
}

// Certificate kinds.
const (
	CertWildcard = "wildcard"
	CertCustom   = "custom"
)

// HTTPS states of a custom domain, as students see them.
const (
	HTTPSActive  = "active"  // a valid certificate
	HTTPSPending = "pending" // served over HTTP until one is issued
	HTTPSOff     = "off"     // the platform has no ACME (self-signed)
)

// ChallengePath is where the CA reads HTTP-01 answers.
const ChallengePath = "/.well-known/acme-challenge/"

// challenges are the ACME challenges in progress: TXT records for the apps
// DNS (by label under the apps' domain) and HTTP-01 answers (by token).
type challenges struct {
	mu   sync.Mutex
	txt  map[string]string
	http map[string]string
}

func (c *challenges) setTXT(label, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.txt == nil {
		c.txt = map[string]string{}
	}
	if value == "" {
		delete(c.txt, label)
	} else {
		c.txt[label] = value
	}
}

func (c *challenges) setHTTP(token, keyAuth string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.http == nil {
		c.http = map[string]string{}
	}
	if keyAuth == "" {
		delete(c.http, token)
	} else {
		c.http[token] = keyAuth
	}
}

// zoneRecords adds the TXT challenges to the apps' zone (AppsZone).
func (c *challenges) zoneRecords(zone map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for label, v := range c.txt {
		zone[appsdns.TXTPrefix+label] = v
	}
}

// Challenge answers an HTTP-01 challenge: the key authorization of token,
// or "" when none is in progress.
func (s *Service) Challenge(token string) string {
	s.challenges.mu.Lock()
	defer s.challenges.mu.Unlock()
	return s.challenges.http[token]
}

// CertsEnabled reports whether the control plane gets the apps'
// certificates (an ACME directory is configured).
func (s *Service) CertsEnabled() bool { return s.Certs.ACME.Directory != "" }

// wildcardCerts reports whether the apps' names get the wildcard: every
// server answers the apps' DNS, so DNS-01 works.
func (s *Service) wildcardCerts() bool { return s.CertsEnabled() && s.AppsDNS }

// WildcardCerts reports whether the control plane gets the apps' wildcard
// certificate and sends it to every server: a moved app has its
// certificate on its new server at once (no HTTP-01 there).
func (s *Service) WildcardCerts() bool { return s.wildcardCerts() }

// wildcardNames are the names of the wildcard certificate.
func (s *Service) wildcardNames() []string {
	d := s.Deployer.AppsDomain
	names := []string{"*." + d, "*.ping." + d}
	if s.StatusPage {
		names = append(names, "*.status."+d)
	}
	return names
}

// KickCerts wakes the certificate queue (a domain was just verified).
func (s *Service) KickCerts() {
	select {
	case s.certKicks() <- struct{}{}:
	default:
	}
}

func (s *Service) certKicks() chan struct{} {
	s.certKickOnce.Do(func() { s.certKick = make(chan struct{}, 1) })
	return s.certKick
}

// RunCerts runs the certificate queue until ctx ends.
func (s *Service) RunCerts(ctx context.Context, every time.Duration) {
	if !s.CertsEnabled() {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var alerted time.Time
	for {
		if err := s.CertsOnce(ctx); err != nil && ctx.Err() == nil {
			s.Log.Error("certificates", "err", err)
		}
		if time.Since(alerted) > 24*time.Hour && s.alertWildcard(ctx) {
			alerted = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.certKicks():
		}
	}
}

// CertsOnce queues what lacks a certificate, then works through the due
// rows, oldest first, until none is due or the account's order budget is
// spent.
func (s *Service) CertsOnce(ctx context.Context) error {
	if err := s.queueCerts(ctx); err != nil {
		return err
	}
	for ctx.Err() == nil {
		var name string
		err := s.DB.QueryRow(ctx, `SELECT name FROM certificates WHERE next_attempt_at <= now()
			ORDER BY kind = 'wildcard' DESC, next_attempt_at, name LIMIT 1`).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		more, err := s.certify(ctx, name)
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
	}
	return ctx.Err()
}

// alertWildcard emails the admins when the apps' wildcard certificate
// expires within 14 days (renewal failing for weeks: it's renewed at two
// thirds of its life), and reports whether it did.
func (s *Service) alertWildcard(ctx context.Context) bool {
	if !s.wildcardCerts() {
		return false
	}
	var notAfter time.Time
	var lastErr string
	err := s.DB.QueryRow(ctx, `SELECT not_after, last_error FROM certificates
		WHERE kind = 'wildcard' AND status = 'issued' AND not_after < now() + interval '14 days'`).Scan(&notAfter, &lastErr)
	if err != nil {
		return false
	}
	s.NotifyAdmins(ctx, "The apps' certificate expires soon",
		fmt.Sprintf("The certificate of *.%s expires on %s and couldn't be renewed. Last error: %s\n\nSee the incident runbook (certificates).",
			s.Deployer.AppsDomain, notAfter.UTC().Format(time.RFC1123), cmp.Or(lastErr, "none recorded")))
	return true
}

// queueCerts makes the rows: the wildcard (its names follow the
// configuration), and one per verified custom domain.
func (s *Service) queueCerts(ctx context.Context) error {
	if !s.CertsEnabled() {
		return nil
	}
	if s.wildcardCerts() {
		names := s.wildcardNames()
		// New names make the wildcard due at once; the current certificate
		// keeps serving the names it has until then.
		if _, err := s.DB.Exec(ctx, `INSERT INTO certificates(name, kind, names) VALUES ($1, 'wildcard', $2)
			ON CONFLICT (name) DO UPDATE SET names = EXCLUDED.names, next_attempt_at = now(), attempts = 0
			WHERE certificates.names <> EXCLUDED.names`, names[0], names); err != nil {
			return err
		}
	}
	_, err := s.DB.Exec(ctx, `INSERT INTO certificates(name, kind, names, domain_id)
		SELECT d.hostname, 'custom', ARRAY[d.hostname], d.id FROM domains d WHERE d.verified
		ON CONFLICT DO NOTHING`)
	return err
}

type certRow struct {
	name, kind, status string
	names              []string
	domainID           *int64
	attempts           int
}

// certify works on one due certificate, and reports whether the queue may
// go on (false: the account's order budget is spent).
func (s *Service) certify(ctx context.Context, name string) (bool, error) {
	var c certRow
	err := s.DB.QueryRow(ctx, `SELECT name, kind, status, names, domain_id, attempts FROM certificates WHERE name=$1`, name).
		Scan(&c.name, &c.kind, &c.status, &c.names, &c.domainID, &c.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil // its domain was removed meanwhile
	}
	if err != nil {
		return false, err
	}
	lim := s.Certs.Limits.withDefaults()
	// The account's budget: nothing is due before the oldest order of the
	// window leaves it.
	if wait, err := s.orderWait(ctx, "", 3*time.Hour, lim.OrdersPer3h); err != nil || wait > 0 {
		if err == nil {
			_, err = s.DB.Exec(ctx, `UPDATE certificates SET rate_limited = true, next_attempt_at = now() + make_interval(secs => $2)
				WHERE name = $1`, c.name, wait.Seconds())
		}
		return false, err
	}
	registered, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimPrefix(c.names[0], "*."))
	if err != nil {
		return true, s.certFailed(ctx, c, fmt.Errorf("not a registrable domain: %w", err), 0)
	}
	if wait, err := s.orderWait(ctx, registered, 7*24*time.Hour, lim.CertsPerDomainWeek); err != nil || wait > 0 {
		if err == nil {
			_, err = s.DB.Exec(ctx, `UPDATE certificates SET rate_limited = true, next_attempt_at = now() + make_interval(secs => $2)
				WHERE name = $1`, c.name, wait.Seconds())
		}
		return err == nil, err
	}
	issuer, err := s.issuer(ctx)
	if err != nil {
		return false, err
	}
	var cert *acme.Cert
	if c.kind == CertWildcard {
		cert, err = issuer.ObtainDNS(ctx, c.names)
	} else {
		// Ask only while the name still points here: a failed validation
		// counts against the CA's limits.
		if why, err := s.customDomainReady(ctx, *c.domainID); err != nil || why != "" {
			if err == nil {
				err = s.certFailed(ctx, c, errors.New(why), 0)
			}
			return true, err
		}
		cert, err = issuer.ObtainHTTP(ctx, c.names)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if _, rerr := s.DB.Exec(ctx, `INSERT INTO acme_orders(registered, ok) VALUES ($1, $2)`, registered, err == nil); rerr != nil {
		return false, rerr
	}
	if err != nil {
		retry, limited := acme.RateLimited(err)
		if limited && retry <= 0 {
			retry = lim.RateLimitedFallback
		}
		if !limited {
			retry = 0
		}
		return true, s.certFailed(ctx, c, err, retry)
	}
	return true, s.certIssued(ctx, c, cert)
}

// orderWait is how long until one more order fits the window (0: now):
// the account's (registered ""), or a registered domain's issued ones.
func (s *Service) orderWait(ctx context.Context, registered string, window time.Duration, limit int) (time.Duration, error) {
	var n int
	var oldest *time.Time
	err := s.DB.QueryRow(ctx, `SELECT count(*), min(created_at) FROM (
		SELECT created_at FROM acme_orders
		WHERE created_at > now() - make_interval(secs => $1) AND ($2 = '' OR (registered = $2 AND ok))
		ORDER BY created_at DESC LIMIT $3) o`, window.Seconds(), registered, limit).Scan(&n, &oldest)
	if err != nil || n < limit || oldest == nil {
		return 0, err
	}
	return max(time.Until(oldest.Add(window)), time.Minute), nil
}

// customDomainReady says why a custom domain can't be asked for now ("":
// it can): it must still point to its app's server.
func (s *Service) customDomainReady(ctx context.Context, domainID int64) (string, error) {
	var host, app string
	var appID int64
	err := s.DB.QueryRow(ctx, `SELECT d.hostname, a.id, a.name FROM domains d JOIN apps a ON a.id = d.app_id WHERE d.id=$1`, domainID).
		Scan(&host, &appID, &app)
	if err != nil {
		return "", err
	}
	if !s.pointsHere(ctx, host, s.Deployer.Hostname(app), s.appNodeIP(ctx, appID)) {
		return fmt.Sprintf("%s doesn't point to FodyCloud any more: check its DNS record", host), nil
	}
	return "", nil
}

// certFailed records a failure: the CA's limit (retry > 0) is waited out;
// other errors are retried after 5 min, then twice as long each time (the
// CA allows 5 failed validations per name and hour), up to a day.
func (s *Service) certFailed(ctx context.Context, c certRow, cause error, retry time.Duration) error {
	limited := retry > 0
	msg := cause.Error()
	if limited {
		msg = "the certificate authority's rate limit: " + msg
	} else {
		retry = min(5*time.Minute<<min(c.attempts, 12), s.Certs.Limits.withDefaults().FailedRetryMax)
	}
	if len(msg) > 500 {
		msg = msg[:500] + "…"
	}
	s.Log.Warn("certificate not issued", "name", c.name, "retry_in", retry, "err", cause)
	_, err := s.DB.Exec(ctx, `UPDATE certificates SET attempts = attempts + $2, last_error = $3, rate_limited = $4,
		next_attempt_at = now() + make_interval(secs => $5) WHERE name = $1`,
		c.name, map[bool]int{true: 0, false: 1}[limited], msg, limited, retry.Seconds())
	return err
}

// certIssued stores a certificate, its key sealed, due again at two thirds
// of its life, and emails the owner of a custom domain issued for the
// first time.
func (s *Service) certIssued(ctx context.Context, c certRow, cert *acme.Cert) error {
	key, err := s.seal(string(cert.KeyPEM), certContext(c.name))
	if err != nil {
		return err
	}
	renew := cert.NotBefore.Add(cert.NotAfter.Sub(cert.NotBefore) * 2 / 3)
	if _, err := s.DB.Exec(ctx, `UPDATE certificates SET status = 'issued', cert_pem = $2, key_sealed = $3,
		not_after = $4, next_attempt_at = $5, attempts = 0, last_error = '', rate_limited = false, issued_at = now()
		WHERE name = $1`, c.name, string(cert.CertPEM), key, cert.NotAfter, renew); err != nil {
		return err
	}
	s.Log.Info("certificate issued", "name", c.name, "not_after", cert.NotAfter)
	if c.kind != CertCustom || c.status == "issued" {
		return nil
	}
	var email, app string
	if err := s.DB.QueryRow(ctx, `SELECT u.email, a.name FROM domains d JOIN apps a ON a.id = d.app_id
		JOIN users u ON u.id = a.user_id WHERE d.id = $1`, *c.domainID).Scan(&email, &app); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	s.mail(ctx, email, "https-ready", map[string]string{"Host": c.name, "App": app})
	return nil
}

func certContext(name string) string { return "cert:" + name }

// issuer is the ACME client, made once: the account is created and
// registered the first time, its key sealed in acme_account.
func (s *Service) issuer(ctx context.Context) (Issuer, error) {
	s.certMu.Lock()
	defer s.certMu.Unlock()
	if s.Issuer != nil {
		return s.Issuer, nil
	}
	cfg := s.Certs.ACME
	var sealed, url string
	err := s.DB.QueryRow(ctx, `SELECT key_sealed, url FROM acme_account WHERE id = 1 AND directory = $1`, cfg.Directory).Scan(&sealed, &url)
	var account acme.Account
	switch {
	case errors.Is(err, pgx.ErrNoRows): // first use, or another CA
		if account.KeyPEM, err = acme.NewAccountKey(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		key, err := s.open(sealed, "acme-account")
		if err != nil {
			return nil, err
		}
		account = acme.Account{KeyPEM: []byte(key), URL: url}
	}
	client, err := acme.New(ctx, cfg, account, dnsChallenger{s}, s.challengePublished, httpChallenger{s})
	if err != nil {
		return nil, err
	}
	if account.URL == "" {
		sealed, err := s.seal(string(account.KeyPEM), "acme-account")
		if err != nil {
			return nil, err
		}
		if _, err := s.DB.Exec(ctx, `INSERT INTO acme_account(id, directory, key_sealed, url) VALUES (1, $1, $2, $3)
			ON CONFLICT (id) DO UPDATE SET directory = $1, key_sealed = $2, url = $3`,
			cfg.Directory, sealed, client.Account().URL); err != nil {
			return nil, err
		}
	}
	s.Issuer = client
	return client, nil
}

// dnsChallenger presents DNS-01 challenges in the apps' zone.
type dnsChallenger struct{ s *Service }

// label is the challenge's name under the apps' domain, and its TXT value
// (RFC 8555 §8.4). lego's dns01.GetChallengeInfo would follow CNAMEs over
// the network; these names are ours.
func (d dnsChallenger) label(domain, keyAuth string) (string, string, error) {
	fqdn := "_acme-challenge." + strings.TrimSuffix(strings.TrimPrefix(domain, "*."), ".")
	label, ok := strings.CutSuffix(fqdn, "."+d.s.Deployer.AppsDomain)
	if !ok {
		return "", "", fmt.Errorf("%s is not under %s", fqdn, d.s.Deployer.AppsDomain)
	}
	sum := sha256.Sum256([]byte(keyAuth))
	return label, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func (d dnsChallenger) Present(_ context.Context, domain, _, keyAuth string) error {
	label, value, err := d.label(domain, keyAuth)
	if err != nil {
		return err
	}
	d.s.challenges.setTXT(label, value)
	d.s.challengeAt.Store(d.s.now().UnixNano())
	return nil
}

func (d dnsChallenger) CleanUp(_ context.Context, domain, _, keyAuth string) error {
	label, _, err := d.label(domain, keyAuth)
	if err == nil {
		d.s.challenges.setTXT(label, "")
	}
	return err
}

// Timeout: how long the queue waits for every server to publish it.
func (dnsChallenger) Timeout() (time.Duration, time.Duration) {
	return 3 * time.Minute, 3 * time.Second
}

// ZoneSettle is how long after a change the control plane's own zone file
// holds it (written every 10 s).
const ZoneSettle = 12 * time.Second

// challengePublished replaces lego's DNS propagation check: the records are
// ours, so they are out once this server's zone file and every agent's copy
// hold them. Agents silent for 2 minutes are left out (their server is
// down, and the CA asks the others).
func (s *Service) challengePublished(ctx context.Context) (bool, error) {
	at := time.Unix(0, s.challengeAt.Load())
	if s.now().Sub(at) < ZoneSettle {
		return false, nil
	}
	stale, err := s.StaleZoneCopies(ctx, at)
	if err != nil || len(stale) == 0 {
		return err == nil, err
	}
	copies := s.ZoneCopies()
	for _, n := range stale {
		if copies[n].After(at.Add(-2 * time.Minute)) {
			return false, nil
		}
	}
	return true, nil
}

// httpChallenger presents HTTP-01 challenges, answered by Challenge.
type httpChallenger struct{ s *Service }

func (h httpChallenger) Present(_ context.Context, _, token, keyAuth string) error {
	h.s.challenges.setHTTP(token, keyAuth)
	return nil
}

func (h httpChallenger) CleanUp(_ context.Context, _, token, _ string) error {
	h.s.challenges.setHTTP(token, "")
	return nil
}
