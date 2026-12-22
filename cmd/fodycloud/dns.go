// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"

	"github.com/fodydev/fodycloud/internal/appsdns"
)

// runDNS runs the authoritative DNS server of apps.<domain> (platforms with
// several nodes). Its settings come from OpenTofu; its records from the zone
// file the control plane or the agent of this server keeps up to date.
// `fodycloud dns check` asks the running server for the zone's SOA (the
// container's health check).
func runDNS(ctx context.Context, log *slog.Logger, args []string) error {
	addr := cmp.Or(os.Getenv("FC_DNS_ADDR"), ":53")
	zone := "apps." + strings.Trim(os.Getenv("FC_BASE_DOMAIN"), ".") + "."
	if len(args) > 0 && args[0] == "check" {
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return err
		}
		return appsdns.CheckSOA(ctx, net.JoinHostPort("127.0.0.1", port), zone)
	}
	s, err := appsdns.New(appsdns.Config{
		BaseDomain:  os.Getenv("FC_BASE_DOMAIN"),
		NameServers: strings.Split(os.Getenv("FC_DNS_NAMESERVERS"), ","),
		DefaultIP:   os.Getenv("FC_DNS_DEFAULT_IP"),
		ZoneFile:    cmp.Or(os.Getenv("FC_DNS_ZONE_FILE"), "/var/lib/fodycloud-dns/zone.json"),
		Log:         log.With("component", "dns"),
	})
	if err != nil {
		return err
	}
	addrs, err := dnsListenAddrs(addr)
	if err != nil {
		return err
	}
	return s.ListenAndServe(ctx, addrs)
}

// dnsListenAddrs expands ":port" to 127.0.0.1 (the health check) and each
// IPv4 address of the server's interfaces, rather than 0.0.0.0: the
// server's own resolver (systemd-resolved) holds 127.0.0.53:53, and a
// wildcard bind would conflict with it. An address with a host is used as is.
func dnsListenAddrs(addr string) ([]string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("FC_DNS_ADDR %q: %w", addr, err)
	}
	if host != "" {
		return []string{addr}, nil
	}
	ifaddrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	addrs := []string{net.JoinHostPort("127.0.0.1", port)}
	for _, a := range ifaddrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			addrs = append(addrs, net.JoinHostPort(n.IP.String(), port))
		}
	}
	return addrs, nil
}
