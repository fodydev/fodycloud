// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package acme gets certificates from an ACME CA (Let's Encrypt, or the
// test CA) for the control plane, with lego (MIT): the wildcard of the
// apps' names through DNS-01, answered by the platform's own apps DNS, and
// custom domains through HTTP-01, answered by the control plane through
// every server's Traefik. Which names to ask for, and when, is the
// service's (internal/service/certs.go).
package acme

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	legoacme "github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
	"github.com/go-acme/lego/v5/lego"
	legolog "github.com/go-acme/lego/v5/log"
	"github.com/go-acme/lego/v5/registration"
)

// Config is the CA and the account.
type Config struct {
	Directory string // the CA's directory URL
	Email     string
	// Roots, when set, are the CA's root certificates (PEM): the test CA.
	Roots []byte
}

// Account is the ACME account: its key (PEM) and URL ("" before it's
// registered).
type Account struct {
	KeyPEM []byte
	URL    string
}

// SetLogger sends lego's own lines (registration, challenges, issuance)
// to l. Without it lego writes them to stdout with its own handler: no
// server or component, FC_LOG_LEVEL ignored, errors not counted.
func SetLogger(l *slog.Logger) { legolog.SetDefault(l) }

// NewAccountKey makes an account key (ECDSA P-256), PEM-encoded.
func NewAccountKey() ([]byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// Cert is an issued certificate: the chain and the key, both PEM.
type Cert struct {
	CertPEM, KeyPEM     []byte
	NotBefore, NotAfter time.Time
}

// Client gets certificates for one account.
type Client struct {
	dns, http *lego.Client
	account   Account
}

type user struct {
	email string
	key   crypto.Signer
	reg   *legoacme.ExtendedAccount
}

func (u *user) GetEmail() string                           { return u.email }
func (u *user) GetRegistration() *legoacme.ExtendedAccount { return u.reg }
func (u *user) GetPrivateKey() crypto.Signer               { return u.key }

// New opens the account, registering it when it has no URL yet; the
// returned Client's Account has the URL to store.
//
// published replaces lego's DNS propagation check: it reports whether the
// TXT records dnsProvider presented are out (they're the platform's own).
func New(ctx context.Context, c Config, a Account, dnsProvider challenge.Provider, published func(context.Context) (bool, error),
	httpProvider challenge.Provider) (*Client, error) {
	block, _ := pem.Decode(a.KeyPEM)
	if block == nil {
		return nil, errors.New("acme: invalid account key")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("acme: account key: %w", err)
	}
	u := &user{email: c.Email, key: key}
	if a.URL != "" {
		u.reg = &legoacme.ExtendedAccount{Location: a.URL}
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	if len(c.Roots) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(c.Roots) {
			return nil, errors.New("acme: no certificate in the CA roots")
		}
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	}
	mk := func() (*lego.Client, error) {
		cfg := lego.NewConfig(u)
		cfg.CADirURL, cfg.HTTPClient, cfg.UserAgent = c.Directory, client, "fodycloud"
		cfg.Certificate.Timeout = 2 * time.Minute
		return lego.NewClient(cfg)
	}
	out := &Client{account: a}
	if out.dns, err = mk(); err != nil {
		return nil, err
	}
	if a.URL == "" {
		reg, err := out.dns.Registration.Register(ctx, registration.RegisterOptions{TermsOfServiceAgreed: true})
		if err != nil {
			return nil, fmt.Errorf("acme: register the account: %w", err)
		}
		u.reg, out.account.URL = reg, reg.Location
		if out.dns, err = mk(); err != nil {
			return nil, err
		}
	}
	if out.http, err = mk(); err != nil {
		return nil, err
	}
	// Each client offers one challenge type: lego would otherwise pick
	// HTTP-01 for a custom domain and DNS-01 for the wildcard by itself,
	// but a custom domain must never try our DNS (it isn't ours).
	if dnsProvider != nil {
		check := dns01.WrapPreCheck(func(ctx context.Context, _, _, _ string, _ dns01.PreCheckFunc) (bool, error) {
			return published(ctx)
		})
		if err := out.dns.Challenge.SetDNS01Provider(dnsProvider, check); err != nil {
			return nil, err
		}
	}
	if httpProvider != nil {
		if err := out.http.Challenge.SetHTTP01Provider(httpProvider); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Account is the account, with its URL once registered.
func (c *Client) Account() Account { return c.account }

// ObtainDNS gets a certificate for names through DNS-01 (the wildcard).
func (c *Client) ObtainDNS(ctx context.Context, names []string) (*Cert, error) {
	return obtain(ctx, c.dns, names)
}

// ObtainHTTP gets a certificate for names through HTTP-01 (custom domains).
func (c *Client) ObtainHTTP(ctx context.Context, names []string) (*Cert, error) {
	return obtain(ctx, c.http, names)
}

func obtain(ctx context.Context, l *lego.Client, names []string) (*Cert, error) {
	res, err := l.Certificate.Obtain(ctx, certificate.ObtainRequest{Domains: names, Bundle: true, KeyType: certcrypto.EC256})
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(res.Certificate)
	if block == nil {
		return nil, errors.New("acme: no certificate in the CA's answer")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	return &Cert{CertPEM: res.Certificate, KeyPEM: res.PrivateKey, NotBefore: leaf.NotBefore, NotAfter: leaf.NotAfter}, nil
}

// RateLimited reports whether err is the CA's rate limit, and how long it
// asks to wait (0: not said).
func RateLimited(err error) (time.Duration, bool) {
	var rl *legoacme.RateLimitedError
	if errors.As(err, &rl) {
		return rl.RetryAfter, true
	}
	var pd *legoacme.ProblemDetails
	if errors.As(err, &pd) && pd.Type == legoacme.RateLimitedErrorType {
		return pd.RetryAfter, true
	}
	return 0, false
}
