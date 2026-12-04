// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/miekg/dns"

	"github.com/fodydev/fodycloud/internal/config"
	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/service"
)

// healthConfig is what this server's health report checks (internal/health):
// the same on the control plane's server and on the others.
func healthConfig(cfg *config.Config, local *node.Local) health.Config {
	c := health.Config{DiskPath: cfg.WorkDir, HostDir: cfg.HostStatusDir}
	if local.AppsDB.Enabled() {
		c.AppsDB = local.AppsDB.Ping
	}
	if cfg.DNSZoneFile != "" && cfg.PublicIP != "" {
		zone := dns.Fqdn(cfg.AppsDomain())
		addr := net.JoinHostPort(cfg.PublicIP, "53")
		c.DNS = func(ctx context.Context) error { return checkSOA(ctx, addr, zone) }
	}
	if local.Docker != nil {
		c.Restarting = func(ctx context.Context) ([]string, error) {
			out, err := local.Docker.Run(ctx, "ps", "--filter", "label=fodycloud.app", "--filter", "status=restarting",
				"--format", `{{.Label "fodycloud.app"}}`)
			if err != nil {
				return nil, err
			}
			return strings.Fields(out), nil
		}
	}
	return c
}

// checkSOA asks a DNS server for a zone's SOA: it answers the zone.
func checkSOA(ctx context.Context, addr, zone string) error {
	m := new(dns.Msg)
	m.SetQuestion(zone, dns.TypeSOA)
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

// recordHealth stores the control plane's own server's report every
// interval (the agents of the other servers send theirs).
func recordHealth(ctx context.Context, svc *service.Service, nodeName string, c health.Config, every time.Duration, log *slog.Logger) {
	for {
		if err := svc.RecordHealth(ctx, nodeName, health.Collect(ctx, c)); err != nil && ctx.Err() == nil {
			log.Error("health report", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
