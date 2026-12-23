// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package appsdns is the authoritative DNS server of apps.<domain>, run on
// every server of a platform with several nodes (`fodycloud dns`). The
// operator delegates apps.<domain> to these servers (NS records), and each
// answers <app>.apps.<domain> with the public IP of the node the app runs
// on: visitors go straight to that node, with no detour through the
// control plane, and every server gives the same answers, so resolution
// survives the loss of any one of them.
//
// The records come from a zone file (Zone, JSON) written by the control
// plane on its server and by the agent on the others; the server reloads it
// when it changes and keeps the last valid copy, so it goes on answering
// while they restart. Names it has no record for get DefaultIP (the control
// plane's server), as the single wildcard record did: its "not found" page.
package appsdns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/fodydev/fodycloud/internal/fsutil"
)

// TTL of every answer, negative ones included (the SOA minimum): short, so
// an app moved to another node is followed within a minute.
const TTL = 60

// Zone is the content of the zone file: app name → IPv4 address of its node.
type Zone struct {
	Serial  string            `json:"serial"` // changes whenever Records do
	Records map[string]string `json:"records"`
}

// NewZone builds a Zone and its serial (a hash of the records).
func NewZone(records map[string]string) Zone {
	names := make([]string, 0, len(records))
	for n := range records {
		names = append(names, n)
	}
	slices.Sort(names)
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s=%s\n", n, records[n])
	}
	return Zone{Serial: hex.EncodeToString(h.Sum(nil))[:16], Records: records}
}

// WriteZone replaces the zone file atomically (the server never reads half
// a file).
func WriteZone(path string, z Zone) error {
	b, err := json.Marshal(z)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, b, 0o644)
}

// ReadZone reads a zone file.
func ReadZone(path string) (Zone, error) {
	var z Zone
	b, err := os.ReadFile(path)
	if err != nil {
		return z, err
	}
	if err := json.Unmarshal(b, &z); err != nil {
		return z, fmt.Errorf("zone file %s: %w", path, err)
	}
	return z, nil
}

// Config of a Server.
type Config struct {
	BaseDomain  string   // fodycloud.example: the server answers for apps.<BaseDomain>
	NameServers []string // the NS names of apps.<BaseDomain> (ns-<node>.<BaseDomain>)
	DefaultIP   string   // the control plane's server: names with no record
	ZoneFile    string
	Log         *slog.Logger
}

// Server answers DNS queries for apps.<domain>.
type Server struct {
	zone      string // apps.<domain>., lower case
	ns        []string
	mbox      string
	defaultIP net.IP
	file      string
	log       *slog.Logger

	mu      sync.RWMutex
	records map[string]net.IP
	txt     map[string]string // ACME challenges (TXTPrefix records)
	serial  uint32
	stamp   fileStamp // of the last file read, valid or not
}

type fileStamp struct {
	mod  time.Time
	size int64
}

var appLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// PingSuffix marks a node's latency probe in the zone: "<node>.ping" (the
// dashboard times https://<node>.ping.apps.<domain>/ to suggest the closest
// region). Apps have one label, so these never collide with an app.
const PingSuffix = ".ping"

// StatusSuffix marks a node's copy of the status page in the zone:
// "<node>.status" (https://<node>.status.apps.<domain>/).
const StatusSuffix = ".status"

// CheckSOA asks the DNS server at addr for zone's SOA: whether it answers
// the zone (its health check, and the servers' health reports).
func CheckSOA(ctx context.Context, addr, zone string) error {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(zone), dns.TypeSOA)
	c := &dns.Client{Timeout: 3 * time.Second}
	r, _, err := c.ExchangeContext(ctx, m, addr)
	if err != nil {
		return err
	}
	if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		return fmt.Errorf("SOA %s: rcode %s, %d answers", zone, dns.RcodeToString[r.Rcode], len(r.Answer))
	}
	return nil
}

// PingHost is node's latency probe: <node>.ping.<appsDomain>.
func PingHost(node, appsDomain string) string { return node + PingSuffix + "." + appsDomain }

// StatusHost is node's copy of the status page: <node>.status.<appsDomain>.
func StatusHost(node, appsDomain string) string { return node + StatusSuffix + "." + appsDomain }

// validName: an app's label, or a node's "<label>.ping" or "<label>.status".
func validName(name string) bool {
	for _, suffix := range []string{PingSuffix, StatusSuffix} {
		if node, ok := strings.CutSuffix(name, suffix); ok {
			return appLabel.MatchString(node)
		}
	}
	return appLabel.MatchString(name)
}

// New checks the configuration and loads the zone file if there is one.
func New(c Config) (*Server, error) {
	base := strings.ToLower(strings.Trim(c.BaseDomain, "."))
	if base == "" {
		return nil, errors.New("apps DNS: the base domain is empty")
	}
	ip := net.ParseIP(c.DefaultIP).To4()
	if ip == nil {
		return nil, fmt.Errorf("apps DNS: default IP %q isn't an IPv4 address", c.DefaultIP)
	}
	if len(c.NameServers) == 0 {
		return nil, errors.New("apps DNS: no name servers")
	}
	s := &Server{zone: "apps." + base + ".", mbox: "hostmaster." + base + ".", defaultIP: ip,
		file: c.ZoneFile, log: c.Log, records: map[string]net.IP{}}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	for _, n := range c.NameServers {
		if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
			s.ns = append(s.ns, dns.Fqdn(n))
		}
	}
	if len(s.ns) == 0 {
		return nil, errors.New("apps DNS: no name servers")
	}
	s.Reload()
	return s, nil
}

// Reload reads the zone file again if it changed since the last read. A
// missing or invalid file keeps the records already loaded.
func (s *Server) Reload() {
	if s.file == "" {
		return
	}
	fi, err := os.Stat(s.file)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("apps DNS: zone file", "err", err)
		}
		return
	}
	st := fileStamp{fi.ModTime(), fi.Size()}
	s.mu.RLock()
	same := st == s.stamp
	s.mu.RUnlock()
	if same {
		return
	}
	z, err := ReadZone(s.file)
	if err != nil {
		s.log.Warn("apps DNS: keeping the previous records", "err", err)
		s.mu.Lock()
		s.stamp = st // don't log it again every few seconds
		s.mu.Unlock()
		return
	}
	recs := make(map[string]net.IP, len(z.Records))
	txt := map[string]string{}
	for name, addr := range z.Records {
		if label, ok := strings.CutPrefix(name, TXTPrefix); ok {
			if challengeName.MatchString(label) && len(addr) < 256 {
				txt[label] = addr
			} else {
				s.log.Warn("apps DNS: skipping an invalid TXT record", "name", label)
			}
			continue
		}
		ip := net.ParseIP(addr).To4()
		if !validName(name) || ip == nil {
			s.log.Warn("apps DNS: skipping an invalid record", "name", name, "ip", addr)
			continue
		}
		recs[name] = ip
	}
	s.mu.Lock()
	s.records, s.txt, s.stamp = recs, txt, st
	s.serial = uint32(st.mod.Unix())
	s.mu.Unlock()
	s.log.Info("apps DNS: zone loaded", "records", len(recs), "serial", z.Serial)
}

// lookup returns the address <name>.apps.<domain> resolves to, and
// whether the name exists: an app's name always does
// (unknown ones get the default IP), a ping name only with a record.
func (s *Server) lookup(name string) (net.IP, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if ip, ok := s.records[name]; ok {
		return ip, true
	}
	if strings.Contains(name, ".") {
		return nil, false
	}
	return s.defaultIP, true
}

func (s *Server) soa() dns.RR {
	s.mu.RLock()
	serial := s.serial
	s.mu.RUnlock()
	return &dns.SOA{Hdr: dns.RR_Header{Name: s.zone, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: TTL},
		Ns: s.ns[0], Mbox: s.mbox, Serial: serial, Refresh: 3600, Retry: 600, Expire: 86400, Minttl: TTL}
}

func hdr(name string, t uint16) dns.RR_Header {
	return dns.RR_Header{Name: name, Rrtype: t, Class: dns.ClassINET, Ttl: TTL}
}

// ServeDNS answers one query (dns.Handler).
func (s *Server) ServeDNS(w dns.ResponseWriter, r *dns.Msg) {
	m := s.answer(r)
	size := uint16(dns.MinMsgSize) // the client's buffer
	if opt := r.IsEdns0(); opt != nil {
		size = max(opt.UDPSize(), dns.MinMsgSize)
		m.SetEdns0(size, false)
	}
	if _, udp := w.RemoteAddr().(*net.UDPAddr); udp {
		m.Truncate(int(size))
	}
	w.WriteMsg(m) //nolint:errcheck // nothing to do for a lost answer
}

func (s *Server) answer(r *dns.Msg) *dns.Msg {
	m := new(dns.Msg)
	m.SetReply(r)
	m.RecursionAvailable = false
	if r.Opcode != dns.OpcodeQuery {
		m.Rcode = dns.RcodeNotImplemented
		return m
	}
	if len(r.Question) != 1 {
		m.Rcode = dns.RcodeFormatError
		return m
	}
	q := r.Question[0]
	name := strings.ToLower(q.Name)
	label, inZone := strings.CutSuffix(name, "."+s.zone)
	if q.Qclass != dns.ClassINET || (name != s.zone && !inZone) {
		m.Rcode = dns.RcodeRefused // not ours, and no recursion
		return m
	}
	m.Authoritative = true
	if name == s.zone {
		switch q.Qtype {
		case dns.TypeSOA:
			m.Answer = append(m.Answer, s.soa())
		case dns.TypeNS:
			for _, n := range s.ns {
				m.Answer = append(m.Answer, &dns.NS{Hdr: hdr(s.zone, dns.TypeNS), Ns: n})
			}
		case dns.TypeANY:
			m.Answer = append(m.Answer, rfc8482(q.Name))
		default:
			m.Ns = append(m.Ns, s.soa()) // no data
		}
		return m
	}
	if s.answerTXT(m, q, label) {
		return m
	}
	ip, exists := s.lookup(label)
	if !exists || !validName(label) {
		m.Rcode = dns.RcodeNameError // apps have one label; ping names need a record
		m.Ns = append(m.Ns, s.soa())
		return m
	}
	switch q.Qtype {
	case dns.TypeA:
		m.Answer = append(m.Answer, &dns.A{Hdr: hdr(q.Name, dns.TypeA), A: ip})
	case dns.TypeANY:
		m.Answer = append(m.Answer, rfc8482(q.Name))
	default: // AAAA and the rest: the name exists, without that type
		m.Ns = append(m.Ns, s.soa())
	}
	return m
}

// TXTPrefix marks a zone record that is a TXT value, not an address: the
// ACME DNS-01 challenges of the platform's wildcard certificate
// ("txt:_acme-challenge" → value, for _acme-challenge.apps.<domain>, and
// "txt:_acme-challenge.ping" for *.ping.apps.<domain>). Agents copy them
// with the rest of the zone.
const TXTPrefix = "txt:"

// challengeName is the only kind of TXT name the zone holds.
var challengeName = regexp.MustCompile(`^_acme-challenge(\.(ping|status))?$`)

// answerTXT answers the ACME challenge names; it reports whether label is
// one.
func (s *Server) answerTXT(m *dns.Msg, q dns.Question, label string) bool {
	if !challengeName.MatchString(label) {
		return false
	}
	s.mu.RLock()
	v, ok := s.txt[label]
	s.mu.RUnlock()
	switch {
	case !ok:
		m.Rcode = dns.RcodeNameError
		m.Ns = append(m.Ns, s.soa())
	case q.Qtype == dns.TypeTXT:
		rr := &dns.TXT{Hdr: hdr(q.Name, dns.TypeTXT), Txt: []string{v}}
		rr.Hdr.Ttl = 0 // a challenge changes from one order to the next
		m.Answer = append(m.Answer, rr)
	default:
		m.Ns = append(m.Ns, s.soa())
	}
	return true
}

// rfc8482 is the minimal answer to an ANY query (RFC 8482): no amplification.
func rfc8482(name string) dns.RR {
	return &dns.HINFO{Hdr: hdr(name, dns.TypeHINFO), Cpu: "RFC8482"}
}

// Serve answers on the UDP sockets pcs and the TCP listeners ls, and
// reloads the zone file every interval, until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, pcs []net.PacketConn, ls []net.Listener, interval time.Duration) error {
	var servers []*dns.Server
	for _, pc := range pcs {
		servers = append(servers, &dns.Server{PacketConn: pc, Handler: s})
	}
	for _, l := range ls {
		servers = append(servers, &dns.Server{Listener: l, Handler: s, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second})
	}
	errc := make(chan error, len(servers))
	for _, srv := range servers {
		go func() { errc <- srv.ActivateAndServe() }()
	}
	stop := func() {
		for _, srv := range servers {
			srv.Shutdown() //nolint:errcheck
		}
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			s.Reload()
		case err := <-errc:
			stop()
			return err
		case <-ctx.Done():
			stop()
			return nil
		}
	}
}

// ListenAndServe listens on each address (UDP and TCP) and serves.
func (s *Server) ListenAndServe(ctx context.Context, addrs []string) error {
	var pcs []net.PacketConn
	var ls []net.Listener
	closeAll := func() {
		for _, pc := range pcs {
			pc.Close()
		}
		for _, l := range ls {
			l.Close()
		}
	}
	for _, addr := range addrs {
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			closeAll()
			return err
		}
		pcs = append(pcs, pc)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			closeAll()
			return err
		}
		ls = append(ls, l)
	}
	s.log.Info("apps DNS listening", "addrs", addrs, "zone", s.zone, "name_servers", s.ns)
	return s.Serve(ctx, pcs, ls, 2*time.Second)
}
