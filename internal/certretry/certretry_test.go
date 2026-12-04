// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package certretry

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A name without its certificate makes the Retrier ask Traefik again once
// it has waited After, then not again before After; names outside the
// platform's domain never count.
func TestCheckAsksAgainForMissingCertificates(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	have := map[string]bool{"shop.apps.fodycloud.example": true}
	r := &Retrier{Domain: "fodycloud.example", Names: []string{"et-1.ping.apps.fodycloud.example"}, Dir: dir,
		After: 15 * time.Minute, Log: quiet(),
		now: func() time.Time { return now },
		listed: func(context.Context) ([]string, error) {
			return []string{"shop.apps.fodycloud.example", "www.student-shop.com"}, nil
		},
		hasCert: func(_ context.Context, n string) bool {
			if n == "www.student-shop.com" {
				t.Errorf("a custom domain was checked")
			}
			return have[n]
		}}
	file := filepath.Join(dir, FileName)
	step := func(d time.Duration, want bool, why string) {
		t.Helper()
		now = now.Add(d)
		if got := r.Check(context.Background()); got != want {
			t.Fatalf("%s: asked again = %v, want %v", why, got, want)
		}
	}
	step(0, false, "first seen without a certificate")
	step(10*time.Minute, false, "missing for 10 minutes")
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the file was written before After")
	}
	step(5*time.Minute, true, "missing for 15 minutes")
	first, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(first), "X-Fodycloud-Cert-Retry") {
		t.Fatalf("the retry file: %q, %v", first, err)
	}
	step(5*time.Minute, false, "5 minutes after asking")
	step(10*time.Minute, true, "15 minutes after asking, still missing")
	second, _ := os.ReadFile(file)
	if string(second) == string(first) {
		t.Error("the file didn't change: Traefik ignores an identical configuration")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}

	// Obtained: nothing to ask; missing again later starts a new wait.
	have["et-1.ping.apps.fodycloud.example"] = true
	step(30*time.Minute, false, "every certificate there")
	delete(have, "et-1.ping.apps.fodycloud.example")
	step(time.Minute, false, "missing again: a new wait")
	step(14*time.Minute, false, "missing again for 14 minutes")
	step(time.Minute, true, "missing again for 15 minutes")
}

// The names come from the routers with a certificate resolver, on the
// containers Traefik routes to.
func TestHostsOf(t *testing.T) {
	inspect := strings.Join([]string{
		`{"health":"healthy","labels":{"traefik.enable":"true","traefik.http.routers.app-shop.rule":"Host(` + "`shop.apps.fodycloud.example`" + `)","traefik.http.routers.app-shop.tls.certresolver":"http",` +
			`"traefik.http.routers.app-shop-custom.rule":"Host(` + "`shop.example.org`" + `) || Host(` + "`www.shop.example.org`" + `)","traefik.http.routers.app-shop-custom.tls.certresolver":"http"}}`,
		// Starting: Traefik doesn't route to it yet.
		`{"health":"starting","labels":{"traefik.http.routers.app-new.rule":"Host(` + "`new.apps.fodycloud.example`" + `)","traefik.http.routers.app-new.tls.certresolver":"http"}}`,
		// No health check; a router without a resolver (self-signed) is skipped.
		`{"health":"","labels":{"traefik.http.routers.cp.rule":"Host(` + "`fodycloud.example`" + `) || Host(` + "`dashboard.fodycloud.example`" + `)","traefik.http.routers.cp.tls.certresolver":"http",` +
			`"traefik.http.routers.other.rule":"Host(` + "`other.fodycloud.example`" + `)","traefik.http.routers.other.tls":"true"}}`,
	}, "\n")
	got := hostsOf(inspect)
	slices.Sort(got)
	want := []string{"dashboard.fodycloud.example", "fodycloud.example", "shop.apps.fodycloud.example", "shop.example.org", "www.shop.example.org"}
	if !slices.Equal(got, want) {
		t.Errorf("hostsOf = %v, want %v", got, want)
	}
	r := &Retrier{Domain: "fodycloud.example", listed: func(context.Context) ([]string, error) { return got, nil }}
	names, _ := r.names(context.Background())
	if !slices.Equal(names, []string{"dashboard.fodycloud.example", "fodycloud.example", "shop.apps.fodycloud.example"}) {
		t.Errorf("the platform's names: %v (custom domains must not count)", names)
	}
}

// certOK tells a real certificate from Traefik's default one.
func TestCertOK(t *testing.T) {
	real, deflt := selfSigned(t, "shop.apps.fodycloud.example"), selfSigned(t, "TRAEFIK DEFAULT CERT")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if h.ServerName == "shop.apps.fodycloud.example" {
			return &real, nil
		}
		return &deflt, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) { c.(*tls.Conn).Handshake(); c.Close() }(c) //nolint:errcheck
		}
	}()
	r := &Retrier{TraefikAddr: ln.Addr().String()}
	if !r.certOK(context.Background(), "shop.apps.fodycloud.example") {
		t.Error("a name with its certificate counts as missing")
	}
	if r.certOK(context.Background(), "new.apps.fodycloud.example") {
		t.Error("Traefik's default certificate counts as the name's")
	}
}

func selfSigned(t *testing.T, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	if strings.Contains(name, ".") {
		tmpl.DNSNames = []string{name}
	} else {
		tmpl.DNSNames = []string{"a1b2c3.traefik.default"} // like Traefik's default certificate
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
