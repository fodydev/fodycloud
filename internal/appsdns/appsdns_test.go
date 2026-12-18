// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package appsdns

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// start runs a server on 127.0.0.1 (UDP and TCP, one port) and returns its
// address.
func start(t *testing.T, zoneFile string) (*Server, string) {
	t.Helper()
	s, err := New(Config{BaseDomain: "fodycloud.example", NameServers: []string{"ns-eu-1.fodycloud.example", "ns-cm-1.fodycloud.example"},
		DefaultIP: "203.0.113.10", ZoneFile: zoneFile})
	if err != nil {
		t.Fatal(err)
	}
	var pc net.PacketConn
	var l net.Listener
	for range 20 { // a free port for both protocols
		pc, err = net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if l, err = net.Listen("tcp", pc.LocalAddr().String()); err == nil {
			break
		}
		pc.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Serve(ctx, []net.PacketConn{pc}, []net.Listener{l}, 50*time.Millisecond); close(done) }() //nolint:errcheck
	t.Cleanup(func() { cancel(); <-done })
	return s, pc.LocalAddr().String()
}

func query(t *testing.T, addr, network, name string, qtype uint16) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	c := &dns.Client{Net: network, Timeout: 2 * time.Second}
	var r *dns.Msg
	var err error
	for range 20 { // the server may still be starting
		if r, _, err = c.Exchange(m, addr); err == nil {
			return r
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s %s over %s: %v", dns.TypeToString[qtype], name, network, err)
	return nil
}

func aOf(t *testing.T, r *dns.Msg) string {
	t.Helper()
	if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("want one answer, got rcode %s, %v", dns.RcodeToString[r.Rcode], r.Answer)
	}
	a, ok := r.Answer[0].(*dns.A)
	if !ok {
		t.Fatalf("answer %v isn't an A record", r.Answer[0])
	}
	if !r.Authoritative || r.Answer[0].Header().Ttl != TTL {
		t.Fatalf("answer not authoritative or TTL %d", r.Answer[0].Header().Ttl)
	}
	return a.A.String()
}

func writeZone(t *testing.T, path string, recs map[string]string) {
	t.Helper()
	if err := WriteZone(path, NewZone(recs)); err != nil {
		t.Fatal(err)
	}
	// The server notices a change by its modification time and size: make
	// sure the time moves even on coarse file systems.
	future := time.Now().Add(time.Duration(len(recs)+1) * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}

func TestAnswers(t *testing.T) {
	file := filepath.Join(t.TempDir(), "zone.json")
	writeZone(t, file, map[string]string{"shop": "203.0.113.12", "blog": "203.0.113.11", "cm-1.ping": "203.0.113.12", "cm-1.status": "203.0.113.12"})
	_, addr := start(t, file)

	for _, network := range []string{"udp", "tcp"} {
		if got := aOf(t, query(t, addr, network, "shop.apps.fodycloud.example", dns.TypeA)); got != "203.0.113.12" {
			t.Errorf("%s: shop = %s, want its node's 203.0.113.12", network, got)
		}
	}
	// Case doesn't matter in DNS names.
	if got := aOf(t, query(t, addr, "udp", "BLOG.Apps.FodyCloud.Example", dns.TypeA)); got != "203.0.113.11" {
		t.Errorf("BLOG = %s, want 203.0.113.11", got)
	}
	// An app with no record (deleted, or not in the file yet): the control
	// plane's server, which shows "No app here".
	if got := aOf(t, query(t, addr, "udp", "unknown.apps.fodycloud.example", dns.TypeA)); got != "203.0.113.10" {
		t.Errorf("unknown = %s, want the default 203.0.113.10", got)
	}

	// AAAA: the name exists, with no data, and the SOA for negative caching.
	r := query(t, addr, "udp", "shop.apps.fodycloud.example", dns.TypeAAAA)
	if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 0 || len(r.Ns) != 1 || r.Ns[0].Header().Rrtype != dns.TypeSOA {
		t.Errorf("AAAA: rcode %s, answer %v, authority %v; want NODATA with the SOA", dns.RcodeToString[r.Rcode], r.Answer, r.Ns)
	}
	// Apps have one label; a node's latency probe has two.
	if r := query(t, addr, "udp", "a.shop.apps.fodycloud.example", dns.TypeA); r.Rcode != dns.RcodeNameError {
		t.Errorf("deeper name: rcode %s, want NXDOMAIN", dns.RcodeToString[r.Rcode])
	}
	if got := aOf(t, query(t, addr, "udp", "cm-1.ping.apps.fodycloud.example", dns.TypeA)); got != "203.0.113.12" {
		t.Errorf("cm-1.ping = %s, want its node's 203.0.113.12", got)
	}
	if got := aOf(t, query(t, addr, "udp", "cm-1.status.apps.fodycloud.example", dns.TypeA)); got != "203.0.113.12" {
		t.Errorf("cm-1.status = %s, want its node's 203.0.113.12", got)
	}
	for _, name := range []string{"et-1.ping.apps.fodycloud.example", "et-1.status.apps.fodycloud.example", "ping.cm-1.apps.fodycloud.example", "x.cm-1.ping.apps.fodycloud.example"} {
		if r := query(t, addr, "udp", name, dns.TypeA); r.Rcode != dns.RcodeNameError {
			t.Errorf("%s: rcode %s, want NXDOMAIN", name, dns.RcodeToString[r.Rcode])
		}
	}

	// The apex: SOA and NS.
	r = query(t, addr, "udp", "apps.fodycloud.example", dns.TypeSOA)
	if len(r.Answer) != 1 || r.Answer[0].(*dns.SOA).Minttl != TTL {
		t.Errorf("SOA: %v", r.Answer)
	}
	r = query(t, addr, "tcp", "apps.fodycloud.example", dns.TypeNS)
	var ns []string
	for _, rr := range r.Answer {
		ns = append(ns, rr.(*dns.NS).Ns)
	}
	if len(ns) != 2 || ns[0] != "ns-eu-1.fodycloud.example." || ns[1] != "ns-cm-1.fodycloud.example." {
		t.Errorf("NS = %v", ns)
	}

	// ANY gets the minimal answer (RFC 8482).
	r = query(t, addr, "udp", "shop.apps.fodycloud.example", dns.TypeANY)
	if len(r.Answer) != 1 || r.Answer[0].Header().Rrtype != dns.TypeHINFO {
		t.Errorf("ANY: %v, want one HINFO", r.Answer)
	}

	// Other zones are refused (no recursion), while the server answers
	// (the queries above are the positive control).
	for _, name := range []string{"fodycloud.example", "example.org", "apps.fodycloud.example.evil.org"} {
		if r := query(t, addr, "udp", name, dns.TypeA); r.Rcode != dns.RcodeRefused || r.Authoritative {
			t.Errorf("%s: rcode %s, want REFUSED", name, dns.RcodeToString[r.Rcode])
		}
	}
}

func TestZoneReload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "zone.json")
	// No file yet: everything goes to the control plane's server.
	_, addr := start(t, file)
	if got := aOf(t, query(t, addr, "udp", "shop.apps.fodycloud.example", dns.TypeA)); got != "203.0.113.10" {
		t.Fatalf("no zone file: shop = %s, want the default", got)
	}

	writeZone(t, file, map[string]string{"shop": "203.0.113.12"})
	waitFor(t, addr, "shop", "203.0.113.12")

	// A broken file keeps the last valid records.
	future := time.Now().Add(time.Hour)
	if err := os.WriteFile(file, []byte(`{"records": {`), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(file, future, future) //nolint:errcheck
	time.Sleep(300 * time.Millisecond)
	if got := aOf(t, query(t, addr, "udp", "shop.apps.fodycloud.example", dns.TypeA)); got != "203.0.113.12" {
		t.Fatalf("after a broken zone file: shop = %s, want the previous 203.0.113.12", got)
	}

	// The app moves to another node; invalid entries are skipped.
	writeZone(t, file, map[string]string{"shop": "203.0.113.11", "Bad Name": "203.0.113.11", "v6": "2001:db8::1"})
	os.Chtimes(file, future.Add(time.Hour), future.Add(time.Hour)) //nolint:errcheck
	waitFor(t, addr, "shop", "203.0.113.11")
	if got := aOf(t, query(t, addr, "udp", "v6.apps.fodycloud.example", dns.TypeA)); got != "203.0.113.10" {
		t.Errorf("an IPv6 record was loaded as A: %s", got)
	}
}

func waitFor(t *testing.T, addr, app, want string) {
	t.Helper()
	var got string
	for range 40 {
		if got = aOf(t, query(t, addr, "udp", app+".apps.fodycloud.example", dns.TypeA)); got == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s = %s, want %s after the zone file changed", app, got, want)
}

func TestNewZoneSerial(t *testing.T) {
	a := NewZone(map[string]string{"x": "203.0.113.10", "y": "203.0.113.11"})
	b := NewZone(map[string]string{"y": "203.0.113.11", "x": "203.0.113.10"})
	c := NewZone(map[string]string{"x": "203.0.113.12", "y": "203.0.113.11"})
	if a.Serial != b.Serial {
		t.Error("the serial depends on map order")
	}
	if a.Serial == c.Serial {
		t.Error("the serial didn't change with a record")
	}
}

func TestNewRefusesBadConfig(t *testing.T) {
	for _, c := range []Config{
		{BaseDomain: "", NameServers: []string{"ns"}, DefaultIP: "203.0.113.10"},
		{BaseDomain: "x.example", NameServers: []string{"ns"}, DefaultIP: "2001:db8::1"},
		{BaseDomain: "x.example", NameServers: nil, DefaultIP: "203.0.113.10"},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("New(%+v) accepted", c)
		}
	}
	if _, err := New(Config{BaseDomain: "x.example", NameServers: []string{"ns.x.example"}, DefaultIP: "203.0.113.10"}); err != nil {
		t.Errorf("a valid config was refused: %v", err)
	}
}

// The ACME challenges of the wildcard certificate are TXT records of the
// zone file; other TXT names stay unknown, and a challenge name has no
// address.
func TestChallengeTXT(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zone.json")
	writeZone(t, path, map[string]string{"shop": "203.0.113.12",
		TXTPrefix + "_acme-challenge":      "abc-123",
		TXTPrefix + "_acme-challenge.ping": "def-456",
		TXTPrefix + "evil":                 "x"})
	_, addr := start(t, path)
	for name, want := range map[string]string{
		"_acme-challenge.apps.fodycloud.example":      "abc-123",
		"_acme-challenge.ping.apps.fodycloud.example": "def-456",
	} {
		r := query(t, addr, "udp", name, dns.TypeTXT)
		if len(r.Answer) != 1 || r.Answer[0].(*dns.TXT).Txt[0] != want || !r.Authoritative {
			t.Errorf("%s TXT: %v, want %q", name, r.Answer, want)
		}
	}
	if r := query(t, addr, "udp", "_acme-challenge.status.apps.fodycloud.example", dns.TypeTXT); r.Rcode != dns.RcodeNameError {
		t.Errorf("a challenge not in the zone: %s", dns.RcodeToString[r.Rcode])
	}
	if r := query(t, addr, "udp", "evil.apps.fodycloud.example", dns.TypeTXT); len(r.Answer) != 0 {
		t.Errorf("another TXT name answered: %v", r.Answer)
	}
	if r := query(t, addr, "udp", "_acme-challenge.apps.fodycloud.example", dns.TypeA); len(r.Answer) != 0 || r.Rcode != dns.RcodeSuccess {
		t.Errorf("A of a challenge name: %v %s", r.Answer, dns.RcodeToString[r.Rcode])
	}
}
