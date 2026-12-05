// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"log/slog"
	"net"

	"github.com/fodydev/fodycloud/internal/appsdns"
	"github.com/fodydev/fodycloud/internal/config"
	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/periodic"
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
		addr := net.JoinHostPort(cfg.PublicIP, "53")
		c.DNS = func(ctx context.Context) error { return appsdns.CheckSOA(ctx, addr, cfg.AppsDomain()) }
	}
	if local.Docker != nil {
		c.Restarting = local.RestartingApps
	}
	return c
}

// recordHealth stores the control plane's own server's report every
// health.Every (the agents of the other servers send theirs).
func recordHealth(ctx context.Context, svc *service.Service, nodeName string, c health.Config, log *slog.Logger) {
	periodic.Every(ctx, health.Every, periodic.Logged(log, "health report", func(ctx context.Context) error {
		return svc.RecordHealth(ctx, nodeName, health.Collect(ctx, c))
	}))
}
