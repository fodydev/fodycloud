// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	legoacme "github.com/go-acme/lego/v5/acme"

	"github.com/fodydev/fodycloud/internal/acme"
	"github.com/fodydev/fodycloud/internal/deployer"
)

// fakeIssuer issues self-signed certificates, or refuses the names in
// limited with the CA's rate limit.
type fakeIssuer struct {
	calls   []string
	limited map[string]bool
}

func (f *fakeIssuer) obtain(kind string, names []string) (*acme.Cert, error) {
	f.calls = append(f.calls, kind+":"+names[0])
	if f.limited[names[0]] {
		return nil, &legoacme.ProblemDetails{Type: legoacme.RateLimitedErrorType, Detail: "too many certificates", RetryAfter: 2 * time.Hour}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now().Truncate(time.Second)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: now, NotAfter: now.Add(90 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return &acme.Cert{CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		KeyPEM:    pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}),
		NotBefore: tmpl.NotBefore, NotAfter: tmpl.NotAfter}, nil
}

func (f *fakeIssuer) ObtainDNS(_ context.Context, names []string) (*acme.Cert, error) {
	return f.obtain("dns", names)
}

func (f *fakeIssuer) ObtainHTTP(_ context.Context, names []string) (*acme.Cert, error) {
	return f.obtain("http", names)
}

// The queue gets the wildcard and the verified custom domains, keeps keys
// sealed, waits out the CA's rate limit and its own budget, and the
// servers' Traefik file routes a pending domain over HTTP.
func TestCertQueueDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	s.AppsDNS = true
	s.Log = slog.New(slog.DiscardHandler)
	issuer := &fakeIssuer{limited: map[string]bool{"busy.example.org": true}}
	s.Issuer = issuer
	s.Certs = CertConfig{ACME: acme.Config{Directory: "https://ca.test/directory"}, Limits: CertLimits{OrdersPer3h: 3}}
	pointsHere := map[string]bool{"shop.example.org": true, "busy.example.org": true, "late.example.org": true}
	s.pointsHereHook = func(host string) bool { return pointsHere[host] }

	shop := newApp(t, s, "shop", "")
	mustExec(t, s, `UPDATE apps SET status='running' WHERE id=$1`, shop)
	domain := func(host string, verified bool) int64 {
		var id int64
		if err := s.DB.QueryRow(ctx, `INSERT INTO domains(app_id, hostname, verified) VALUES ($1, $2, $3) RETURNING id`,
			shop, host, verified).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	shopID, busyID := domain("shop.example.org", true), domain("busy.example.org", true)
	domain("unverified.example.org", false)

	if err := s.CertsOnce(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"dns:*.apps.fodycloud.example", "http:busy.example.org", "http:shop.example.org"}
	if !slices.Equal(issuer.calls, want) {
		t.Fatalf("orders %v, want %v (the wildcard first, unverified domains never)", issuer.calls, want)
	}
	var names []string
	var key string
	if err := s.DB.QueryRow(ctx, `SELECT names, key_sealed FROM certificates WHERE kind='wildcard' AND status='issued'`).
		Scan(&names, &key); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"*.apps.fodycloud.example", "*.ping.apps.fodycloud.example"}) || !strings.HasPrefix(key, "fcs1:") {
		t.Errorf("wildcard: names %v, key %.10q", names, key)
	}
	st, err := s.httpsStatus(ctx, busyID)
	if err != nil || st.State != HTTPSPending || !strings.Contains(st.Detail, "rate limit") || st.NextCheck == nil ||
		time.Until(*st.NextCheck) < 110*time.Minute {
		t.Errorf("rate-limited domain: %+v, %v (want pending, retried after the CA's 2 h)", st, err)
	}
	if st, _ := s.httpsStatus(ctx, shopID); st.State != HTTPSActive {
		t.Errorf("issued domain: %+v", st)
	}

	// The Traefik file: the wildcard and shop's certificate, keys open;
	// busy over HTTP too, meanwhile.
	b, etag, err := s.ServerTLS(ctx, "eu-1", "control-plane@docker")
	if err != nil {
		t.Fatal(err)
	}
	f := string(b)
	for _, w := range []string{`"domain-` + itoa(shopID) + `"`, `"domain-` + itoa(busyID) + `-http"`, "app-shop@docker", "BEGIN EC PRIVATE KEY"} {
		if !strings.Contains(f, w) {
			t.Errorf("Traefik file lacks %s:\n%s", w, f)
		}
	}
	if strings.Contains(f, `"domain-`+itoa(shopID)+`-http"`) || strings.Contains(f, "unverified") || strings.Count(f, "BEGIN CERTIFICATE") != 2 {
		t.Errorf("Traefik file: an issued domain over HTTP, an unverified domain, or not 2 certificates:\n%s", f)
	}
	if b2, etag2, _ := s.ServerTLS(ctx, "eu-1", "control-plane@docker"); string(b2) != f || etag2 != etag {
		t.Error("the Traefik file isn't stable")
	}
	if b, _, _ := s.ServerTLS(ctx, "cm-1", "node-wake@file"); strings.Contains(string(b), "domain-") {
		t.Error("another server routes shop's domains")
	}
	mustExec(t, s, `UPDATE apps SET status='sleeping' WHERE id=$1`, shop)
	if b, _, _ := s.ServerTLS(ctx, "eu-1", "control-plane@docker"); strings.Contains(string(b), "app-shop@docker") {
		t.Error("a sleeping app's domains aren't sent to the wake page")
	}

	// The account's budget (3 orders in 3 h) is spent: a new domain waits
	// without an order.
	late := domain("late.example.org", true)
	if err := s.CertsOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(issuer.calls) != 3 {
		t.Errorf("ordered past the budget: %v", issuer.calls)
	}
	if st, _ := s.httpsStatus(ctx, late); st.State != HTTPSPending || !strings.Contains(st.Detail, "rate limit") {
		t.Errorf("over the budget: %+v", st)
	}

	// A domain that no longer points here isn't ordered (a failed
	// validation counts against the CA's limits).
	mustExec(t, s, `DELETE FROM acme_orders`)
	pointsHere["late.example.org"] = false
	mustExec(t, s, `UPDATE certificates SET next_attempt_at = now() WHERE name = 'late.example.org'`)
	if err := s.CertsOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(issuer.calls) != 3 {
		t.Errorf("ordered a domain that doesn't point here: %v", issuer.calls)
	}
	if st, _ := s.httpsStatus(ctx, late); !strings.Contains(st.Detail, "doesn't point to FodyCloud") {
		t.Errorf("not pointing here: %+v", st)
	}

	// Removing the domain removes its certificate.
	mustExec(t, s, `DELETE FROM domains WHERE id=$1`, shopID)
	var n int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM certificates WHERE name='shop.example.org'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("certificate of a removed domain: %d, %v", n, err)
	}
}

func itoa(n int64) string { return big.NewInt(n).String() }
