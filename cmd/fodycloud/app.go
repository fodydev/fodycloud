// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fodydev/fodycloud/docs"
	"github.com/fodydev/fodycloud/internal/acme"
	"github.com/fodydev/fodycloud/internal/appsdb"
	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/certretry"
	"github.com/fodydev/fodycloud/internal/config"
	"github.com/fodydev/fodycloud/internal/db"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/dockercli"
	"github.com/fodydev/fodycloud/internal/mail"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/nodeapi"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/ratelimit"
	"github.com/fodydev/fodycloud/internal/repo"
	"github.com/fodydev/fodycloud/internal/secretbox"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
)

type app struct {
	cfg   *config.Config
	pool  *pgxpool.Pool
	auth  *auth.Store
	mail  *mail.Mailer
	svc   *service.Service
	local *node.Local // the control plane's own server
	hub   *nodeapi.Hub
	nodes []nodeEntry // the other servers
}

// nodeEntry is one server of FC_NODES_FILE.
type nodeEntry struct {
	service.RemoteNode
	BuildConcurrency int `json:"build_concurrency"` // default 2
}

func readNodes(path string) ([]nodeEntry, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []nodeEntry
	if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return list, nil
}

// newLocal builds the Runtime of this server, and its git client.
func newLocal(cfg *config.Config, log *slog.Logger) (*node.Local, *repo.Git) {
	dock := &dockercli.Docker{}
	git := &repo.Git{Timeout: 30 * time.Second}
	dep := &deployer.Deployer{
		Log: log.With("component", "deployer"), Docker: dock, Network: cfg.AppsNetwork, AppsDomain: cfg.AppsDomain(),
		AppsCertResolver: cfg.AppsCertResolver,
		AppPort:          cfg.AppPort, DiskQuota: cfg.DiskQuota, ProbeImage: cfg.ProbeImage, ValkeyImage: cfg.ValkeyImage, Runtime: cfg.AppRuntime,
	}
	b := &builder.Builder{
		Docker: dock, Git: git, Name: cfg.BuilderName, Daemon: cfg.BuildkitContainer,
		Frontend: cfg.RailpackFrontend,
		WorkDir:  cfg.WorkDir, MaxRepoSizeMB: cfg.MaxRepoSizeMB,
	}
	var appsDB *appsdb.Server
	if cfg.AppsDBURL != "" {
		appsDB = &appsdb.Server{AdminURL: cfg.AppsDBURL, Host: cfg.AppsDBHost, Port: 5432, TempFileLimit: cfg.AppsDBTempFileLimit}
	}
	return &node.Local{Deployer: dep, Builder: b, AppsDB: appsDB, Docker: dock, MetricsURL: cfg.TraefikMetricsURL}, git
}

// useSandbox makes the builder run git and railpack on students'
// repositories in a throwaway container (builder.Sandbox).
func useSandbox(ctx context.Context, cfg *config.Config, local *node.Local) error {
	if !cfg.Sandbox {
		return nil
	}
	sb, err := builder.FindSandbox(ctx, local.Docker.Run, cfg.WorkDir, cfg.BuildNetwork, cfg.BuilderMemory, cfg.BuilderCPUs)
	if err != nil {
		return fmt.Errorf("%w (FC_SANDBOX=off only for development outside a container)", err)
	}
	local.Builder.Sandbox = sb
	return nil
}

// runtimes gives each node's Runtime: the local one for the control plane's
// own server, the hub's for the others.
type runtimes struct {
	primary string
	local   node.Runtime
	hub     *nodeapi.Hub
	remote  map[string]bool
}

func (r *runtimes) For(name string) (node.Runtime, error) {
	switch {
	case name == r.primary:
		return r.local, nil
	case r.remote[name]:
		return r.hub.Runtime(name), nil
	}
	return nil, fmt.Errorf("unknown server %q (not in the nodes file)", name)
}

// withCLI is withApp for the admin CLI: its operations on other servers'
// apps go through the running control plane (nodeapi.RelaySocket), the only
// process their agents poll.
func withCLI(ctx context.Context, log *slog.Logger, fn func(*app) error) error {
	return withApp(ctx, log, func(a *app) error {
		a.hub.Relay = nodeapi.RelaySocket
		return fn(a)
	})
}

// withApp loads configuration, connects to the database, applies migrations
// and wires the service.
func withApp(ctx context.Context, log *slog.Logger, fn func(*app) error) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	catalog, err := plans.Load(cfg.PlansFile)
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	nodes, err := readNodes(cfg.NodesFile)
	if err != nil {
		return err
	}
	secrets, err := secretbox.New(cfg.SecretsKeys...)
	if err != nil {
		return fmt.Errorf("FC_SECRETS_KEY: %w", err)
	}
	local, git := newLocal(cfg, log)
	if err := useSandbox(ctx, cfg, local); err != nil {
		return err
	}
	mailer := &mail.Mailer{DB: pool, Log: log.With("component", "mail"), Cfg: mail.Config{
		Host: cfg.SMTPHost, Port: cfg.SMTPPort, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword, From: cfg.MailFrom}}
	a := &app{
		cfg: cfg, pool: pool, local: local, nodes: nodes, mail: mailer,
		auth: &auth.Store{DB: pool, Log: log.With("component", "auth")},
		svc: &service.Service{AbandonGrace: cfg.AbandonGrace, DB: pool, Plans: catalog, Git: git, Deployer: local.Deployer, AppsDB: local.AppsDB, Secrets: secrets, Log: log.With("component", "service"), PublicIP: cfg.PublicIP, AppsDNS: cfg.DNSZoneFile != "", StatusPage: cfg.StatusPage, MailEnabled: mailer.Enabled(),
			Mail: mailer, PublicURL: cfg.PublicURL, RequireVerification: cfg.RequireVerification,
			HomeURL: strings.TrimSuffix(sites.For(cfg.BaseDomain).URL(sites.Home, "/"), "/"), LegalVersion: docs.LegalVersion,
			BuildLimiter: ratelimit.New(20, time.Hour), GrantLimiter: ratelimit.New(10, time.Hour), BuildTimeout: cfg.BuildTimeout, MoveTimeout: cfg.MoveTimeout},
	}
	if a.svc.Certs, err = certConfig(cfg); err != nil {
		return err
	}
	if err := a.svc.RegisterPrimary(ctx, service.PrimaryNode{Region: cfg.Region, RegionLabel: cfg.RegionLabel,
		Node: cfg.NodeName, PublicIP: cfg.PublicIP, NoApps: !cfg.ControlPlaneApps}); err != nil {
		return err
	}
	// After a key change (FC_SECRETS_KEY="<new>,<old>"), the secrets move
	// to the new key, so the old one can be removed.
	if n, err := a.svc.ResealSecrets(ctx); err != nil {
		return fmt.Errorf("sealing the secrets with the current key: %w", err)
	} else if n > 0 {
		log.With("component", "main").Info("secrets sealed with the current key", "count", n)
	}
	remote := map[string]bool{}
	list := make([]service.RemoteNode, len(nodes))
	for i, n := range nodes {
		list[i], remote[n.Name] = n.RemoteNode, true
	}
	if err := a.svc.RegisterNodes(ctx, list); err != nil {
		return err
	}
	a.hub = &nodeapi.Hub{Auth: a.svc.AuthenticateNode, Log: log.With("component", "hub"),
		Seen: func(ctx context.Context, node, version string) {
			if err := a.svc.Heartbeat(ctx, node, version); err != nil {
				log.With("component", "hub").Error("node heartbeat", "node", node, "err", err)
			}
		}}
	a.svc.Runtimes = &runtimes{primary: cfg.NodeName, local: local, hub: a.hub, remote: remote}
	if len(nodes) > 0 { // the agents fetch the zone (serve sets hub.Zone)
		a.svc.ZoneCopies = a.hub.ZoneCopies
		a.svc.AgentPolls = a.hub.Polls
	}
	return fn(a)
}

// certConfig is the certificate queue's ACME account and limits.
func certConfig(cfg *config.Config) (service.CertConfig, error) {
	c := service.CertConfig{ACME: acme.Config{Directory: cfg.ACMEDirectory, Email: cfg.ACMEEmail},
		Limits: service.CertLimits{OrdersPer3h: cfg.ACMEOrdersPer3h, CertsPerDomainWeek: cfg.ACMECertsPerDomainWeek}}
	if cfg.ACMEDirectory != "" && cfg.ACMECAFile != "" {
		roots, err := os.ReadFile(cfg.ACMECAFile)
		if err != nil {
			return c, fmt.Errorf("FC_ACME_CA_FILE: %w", err)
		}
		c.ACME.Roots = roots
	}
	return c, nil
}

// certRetrier watches this server's certificates (internal/certretry);
// nil without ACME or without Traefik's directory. names are the server's
// own file-provider names (latency probe, status copy).
func certRetrier(cfg *config.Config, log *slog.Logger, names ...string) *certretry.Retrier {
	if cfg.CertRetryDir == "" || cfg.AppsCertResolver == "" {
		return nil
	}
	return &certretry.Retrier{Docker: &dockercli.Docker{}, Domain: cfg.BaseDomain, Names: names, Dir: cfg.CertRetryDir,
		Every: min(5*time.Minute, cfg.CertRetryAfter/3), After: cfg.CertRetryAfter, Log: log.With("component", "certretry")}
}
