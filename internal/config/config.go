// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads the control-plane configuration from the environment.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/oauth"
	"github.com/fodydev/fodycloud/internal/secretbox"
)

// Config holds every setting of the control plane.
type Config struct {
	ListenAddr  string // HTTP listen address of the dashboard/API/MCP server
	DatabaseURL string
	// SecretsKeys seal the students' secrets in the database (secretbox):
	// FC_SECRETS_KEY, comma-separated base64 keys, the first one current.
	// Control plane only.
	SecretsKeys [][]byte
	BaseDomain  string // e.g. fodycloud.example
	PublicURL   string // e.g. https://dashboard.fodycloud.example

	// Traefik certificate resolvers ("" means: no ACME, self-signed).
	AppsCertResolver string // for <app>.apps.<base>

	PlansFile    string
	AppsNetwork  string // shared student-app network
	BuildNetwork string // network of the buildx builder container
	BuilderName  string
	// BuildkitContainer: the rootless BuildKit daemon's container.
	BuildkitContainer string
	// ControlPlaneApps: students' apps may run on the control plane's
	// server (FC_CONTROL_PLANE_APPS=off keeps it draining).
	ControlPlaneApps bool
	// AppRuntime runs the students' apps: runc, or runsc (gVisor).
	AppRuntime       string
	BuilderCPUs      float64
	BuilderMemory    string
	RailpackFrontend string
	WorkDir          string // scratch space for clones and builds (control plane and agents)
	// Sandbox: git and railpack prepare run in a throwaway container
	// (builder.Sandbox); FC_SANDBOX=off runs them in-process, for
	// development outside a container only.
	Sandbox          bool
	BuildConcurrency int
	BuildTimeout     time.Duration
	MoveTimeout      time.Duration // copying a moving app's data
	MaxRepoSizeMB    int64
	DiskQuota        bool   // whether --storage-opt size= is supported on this host
	AppPort          int    // port student apps must listen on ($PORT)
	ProbeImage       string // runs the HTTP health checks of apps (busybox)
	ValkeyImage      string // the apps' caches

	// Traefik's dynamic configuration directory, writable here (""
	// disables certretry), and how long a name of this server lacks its
	// certificate before Traefik is asked again.
	CertRetryDir   string
	CertRetryAfter time.Duration
	// TraefikDir is where the control plane or the agent writes the
	// server's Traefik file of the apps' custom domains and certificates
	// (service.ServerTLS; "" = not written).
	TraefikDir string
	// The control plane's ACME client for the apps' certificates
	// (service/certs.go): ACMEDirectory "" = off; ACMECAFile, a private CA's
	// root (the test CA); the queue's limits.
	ACMEDirectory, ACMEEmail, ACMECAFile    string
	ACMEOrdersPer3h, ACMECertsPerDomainWeek int

	// The apps' PostgreSQL server (empty AppsDBURL = no managed databases):
	// the superuser connection, and the address apps connect to.
	AppsDBURL  string
	AppsDBHost string
	// AppsDBTempFileLimit: temp_file_limit of each app's role (appsdb).
	AppsDBTempFileLimit string
	SecureCookies       bool
	PublicIP            string // this server's: custom domains' DNS instructions, the primary node's address, the DNS self-check

	// The control plane's own server (the primary node) and its region.
	Region      string // e.g. eu
	RegionLabel string // shown to students, e.g. "Europe (Germany)"
	NodeName    string // e.g. eu-1
	// NodesFile lists the other servers and their agents' token hashes
	// (JSON, rendered by OpenTofu; "" = no other servers).
	NodesFile string

	// On another server (`fodycloud node`): the control plane's node API,
	// the file holding this node's token, and an extra CA certificate to
	// trust for it (test platforms with a private CA).
	ControlURL    string
	NodeTokenFile string
	CAFile        string
	// WakeAddr is where the agent serves the visitors of app hosts that no
	// container serves, forwarded to the control plane ("" = not served).
	WakeAddr string

	// DNSZoneFile is the apps' DNS records file (internal/appsdns), written
	// by the control plane on its server and the agent on the others
	// ("" = no apps DNS on this server).
	DNSZoneFile string

	// StatusPage serves status.<domain>, and the copies of the other
	// servers at <node>.status.apps.<domain> (with the apps' DNS).
	StatusPage bool
	// HostStatusDir holds what the host scripts record (last backup,
	// certificate expiry), read-only (internal/health).
	HostStatusDir string

	// Email (empty SMTPHost = no delivery; verification is then not required).
	SMTPHost, SMTPUsername, SMTPPassword, MailFrom string
	SMTPPort                                       int
	RequireVerification                            bool

	// Monitoring.
	TraefikMetricsURL string // internal Prometheus endpoint, used for idle sleep
	AbuseCPUMinutes   int    // consecutive minutes at the CPU limit before a flag
	SignupPerHour     int    // signups and password-reset requests per client IP

	// Abandoned apps: the grace period between the warning email and the
	// stop, and how often the rule is checked (plans set the inactivity delay).
	AbandonGrace         time.Duration
	AbandonCheckInterval time.Duration
	// BandwidthCheckInterval is how often service.CheckBandwidth runs.
	BandwidthCheckInterval time.Duration

	// The platform's operator, named in the legal policies.
	Operator Operator

	// Where users get the platform's source code (AGPL-3.0 section 13): the
	// public repository, and the archive of the exact source the image was
	// built from (absent in development builds).
	SourceURL     string
	SourceArchive string

	// Sign-in with a forge, keyed by provider (github, gitlab, codeberg).
	// Each is optional: a provider is offered only when its client ID and
	// secret are set. With none, students use email and password only.
	OAuth map[string]oauth.App
}

// Load reads the control plane's configuration from environment variables.
func Load() (*Config, error) {
	c, err := load()
	if err != nil {
		return nil, err
	}
	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("FC_DATABASE_URL is required")
	}
	if c.SecretsKeys, err = secretbox.ParseKeys(os.Getenv("FC_SECRETS_KEY")); err != nil {
		return nil, fmt.Errorf("FC_SECRETS_KEY: %w", err)
	}
	return c, nil
}

// LoadNode reads the configuration of a node agent, which has no database.
func LoadNode() (*Config, error) { return load() }

func load() (*Config, error) {
	c := &Config{
		ListenAddr:        env("FC_LISTEN_ADDR", ":8080"),
		DatabaseURL:       os.Getenv("FC_DATABASE_URL"),
		BaseDomain:        os.Getenv("FC_BASE_DOMAIN"),
		AppsCertResolver:  os.Getenv("FC_APPS_CERT_RESOLVER"),
		PlansFile:         env("FC_PLANS_FILE", "/etc/fodycloud/plans.json"),
		AppsNetwork:       env("FC_APPS_NETWORK", "fodycloud-apps"),
		BuildNetwork:      env("FC_BUILD_NETWORK", "fodycloud-build"),
		BuilderName:       env("FC_BUILDER_NAME", "fodycloud-builder"),
		BuildkitContainer: env("FC_BUILDKIT_CONTAINER", "fodycloud-buildkitd"),
		ControlPlaneApps:  env("FC_CONTROL_PLANE_APPS", "on") != "off",
		AppRuntime:        env("FC_APP_RUNTIME", "runc"),
		BuilderMemory:     env("FC_BUILDER_MEMORY", "4g"),
		RailpackFrontend:  env("FC_RAILPACK_FRONTEND", "ghcr.io/railwayapp/railpack-frontend:v0.46.1"),
		WorkDir:           env("FC_WORK_DIR", "/var/lib/fodycloud/work"),
		Sandbox:           env("FC_SANDBOX", "on") != "off",
		PublicIP:          os.Getenv("FC_PUBLIC_IP"),
	}
	var err error
	if c.AppRuntime != "runc" && c.AppRuntime != "runsc" {
		return nil, fmt.Errorf("FC_APP_RUNTIME must be runc or runsc, not %q", c.AppRuntime)
	}
	if c.BuilderCPUs, err = strconv.ParseFloat(env("FC_BUILDER_CPUS", "2"), 64); err != nil {
		return nil, fmt.Errorf("FC_BUILDER_CPUS: %w", err)
	}
	if c.BuildConcurrency, err = strconv.Atoi(env("FC_BUILD_CONCURRENCY", "2")); err != nil {
		return nil, fmt.Errorf("FC_BUILD_CONCURRENCY: %w", err)
	}
	if c.BuildTimeout, err = time.ParseDuration(env("FC_BUILD_TIMEOUT", "15m")); err != nil {
		return nil, fmt.Errorf("FC_BUILD_TIMEOUT: %w", err)
	}
	if c.MoveTimeout, err = time.ParseDuration(env("FC_MOVE_TIMEOUT", "30m")); err != nil {
		return nil, fmt.Errorf("FC_MOVE_TIMEOUT: %w", err)
	}
	c.CertRetryDir = os.Getenv("FC_CERT_RETRY_DIR")
	c.TraefikDir = os.Getenv("FC_TRAEFIK_DIR")
	c.ACMEDirectory, c.ACMEEmail, c.ACMECAFile = os.Getenv("FC_ACME_DIRECTORY"), os.Getenv("FC_ACME_EMAIL"), os.Getenv("FC_ACME_CA_FILE")
	if c.ACMEOrdersPer3h, err = strconv.Atoi(env("FC_ACME_ORDERS_PER_3H", "250")); err != nil || c.ACMEOrdersPer3h < 1 {
		return nil, fmt.Errorf("FC_ACME_ORDERS_PER_3H: %q: a number of 1 or more", os.Getenv("FC_ACME_ORDERS_PER_3H"))
	}
	if c.ACMECertsPerDomainWeek, err = strconv.Atoi(env("FC_ACME_CERTS_PER_DOMAIN_WEEK", "45")); err != nil || c.ACMECertsPerDomainWeek < 1 {
		return nil, fmt.Errorf("FC_ACME_CERTS_PER_DOMAIN_WEEK: %q: a number of 1 or more", os.Getenv("FC_ACME_CERTS_PER_DOMAIN_WEEK"))
	}
	if c.CertRetryAfter, err = time.ParseDuration(env("FC_CERT_RETRY_AFTER", "15m")); err != nil || c.CertRetryAfter < time.Minute {
		return nil, fmt.Errorf("FC_CERT_RETRY_AFTER: %q: a duration of 1m or more", os.Getenv("FC_CERT_RETRY_AFTER"))
	}
	if c.MaxRepoSizeMB, err = strconv.ParseInt(env("FC_MAX_REPO_SIZE_MB", "500"), 10, 64); err != nil {
		return nil, fmt.Errorf("FC_MAX_REPO_SIZE_MB: %w", err)
	}
	if c.AppPort, err = strconv.Atoi(env("FC_APP_PORT", "8080")); err != nil {
		return nil, fmt.Errorf("FC_APP_PORT: %w", err)
	}
	c.ProbeImage = env("FC_PROBE_IMAGE", "busybox:1.38.0")
	c.ValkeyImage = env("FC_VALKEY_IMAGE", "valkey/valkey:9.2-alpine")
	c.AppsDBURL, c.AppsDBHost = os.Getenv("FC_APPS_DB_URL"), os.Getenv("FC_APPS_DB_HOST")
	c.AppsDBTempFileLimit = env("FC_APPS_DB_TEMP_FILE_LIMIT", "1GB")
	c.SMTPHost, c.SMTPUsername, c.SMTPPassword = os.Getenv("FC_SMTP_HOST"), os.Getenv("FC_SMTP_USERNAME"), os.Getenv("FC_SMTP_PASSWORD")
	if c.SMTPPort, err = strconv.Atoi(env("FC_SMTP_PORT", "587")); err != nil {
		return nil, fmt.Errorf("FC_SMTP_PORT: %w", err)
	}
	c.RequireVerification = c.SMTPHost != "" && env("FC_REQUIRE_EMAIL_VERIFICATION", "true") == "true"
	c.TraefikMetricsURL = env("FC_TRAEFIK_METRICS_URL", "http://traefik:8082/metrics")
	if c.AbuseCPUMinutes, err = strconv.Atoi(env("FC_ABUSE_CPU_MINUTES", "30")); err != nil {
		return nil, fmt.Errorf("FC_ABUSE_CPU_MINUTES: %w", err)
	}
	if c.SignupPerHour, err = strconv.Atoi(env("FC_SIGNUP_LIMIT_PER_HOUR", "5")); err != nil {
		return nil, fmt.Errorf("FC_SIGNUP_LIMIT_PER_HOUR: %w", err)
	}
	graceDays, err := strconv.ParseFloat(env("FC_ABANDON_GRACE_DAYS", "7"), 64)
	if err != nil {
		return nil, fmt.Errorf("FC_ABANDON_GRACE_DAYS: %w", err)
	}
	c.AbandonGrace = time.Duration(graceDays * 24 * float64(time.Hour))
	if c.AbandonCheckInterval, err = time.ParseDuration(env("FC_ABANDON_CHECK_INTERVAL", "1h")); err != nil {
		return nil, fmt.Errorf("FC_ABANDON_CHECK_INTERVAL: %w", err)
	}
	if c.BandwidthCheckInterval, err = time.ParseDuration(env("FC_BANDWIDTH_CHECK_INTERVAL", "10m")); err != nil {
		return nil, fmt.Errorf("FC_BANDWIDTH_CHECK_INTERVAL: %w", err)
	}
	c.Operator = Operator{
		Name:         env("FC_OPERATOR_NAME", "the operator of this FodyCloud platform"),
		Country:      env("FC_OPERATOR_COUNTRY", "the operator's country"),
		Email:        env("FC_OPERATOR_EMAIL", "the operator's contact address"),
		DataLocation: env("FC_OPERATOR_DATA_LOCATION", "the operator's servers"),
		LogRetention: env("FC_LOG_RETENTION_DAYS", "14"),
	}
	c.SourceURL = env("FC_SOURCE_URL", "https://github.com/fodydev/fodycloud")
	c.SourceArchive = env("FC_SOURCE_ARCHIVE", "/usr/share/fodycloud/source.tar.gz")
	c.OAuth = map[string]oauth.App{}
	for _, name := range []string{oauth.GitHub, oauth.GitLab, oauth.Codeberg} {
		p := "FC_OAUTH_" + strings.ToUpper(name) + "_"
		c.OAuth[name] = oauth.App{ClientID: os.Getenv(p + "CLIENT_ID"), ClientSecret: os.Getenv(p + "CLIENT_SECRET"),
			URL: os.Getenv(p + "URL"), Label: os.Getenv(p + "LABEL")}
	}
	c.DiskQuota = env("FC_DISK_QUOTA", "false") == "true"
	c.Region = env("FC_REGION", "main")
	c.RegionLabel = env("FC_REGION_LABEL", c.Region)
	c.NodeName = env("FC_NODE_NAME", c.Region+"-1")
	c.NodesFile = os.Getenv("FC_NODES_FILE")
	c.ControlURL = env("FC_CONTROL_URL", "https://nodes."+c.BaseDomain)
	c.NodeTokenFile = env("FC_NODE_TOKEN_FILE", "/etc/fodycloud/node-token")
	c.CAFile = os.Getenv("FC_CA_FILE")
	c.DNSZoneFile = os.Getenv("FC_DNS_ZONE_FILE")
	c.WakeAddr = os.Getenv("FC_WAKE_ADDR")
	c.StatusPage = env("FC_STATUS_PAGE", "false") == "true"
	c.HostStatusDir = env("FC_HOST_STATUS_DIR", "/var/lib/fodycloud-host")
	c.SecureCookies = env("FC_SECURE_COOKIES", "true") == "true"
	if c.BaseDomain == "" {
		return nil, fmt.Errorf("FC_BASE_DOMAIN is required")
	}
	c.PublicURL = env("FC_PUBLIC_URL", "https://dashboard."+c.BaseDomain)
	c.MailFrom = env("FC_MAIL_FROM", "FodyCloud <no-reply@"+c.BaseDomain+">")
	return c, nil
}

// Operator identifies who runs the platform, for the legal policies.
type Operator struct {
	Name         string // legal name, e.g. "FodyDev SARL"
	Country      string // governing law, e.g. "Cameroon"
	Email        string // contact for privacy and abuse
	DataLocation string // where data is stored, e.g. "Cameroon (VPS at …)"
	LogRetention string // days the platform's logs are kept (log_retention_days)
}

// AppsDomain is the parent domain of free student subdomains.
func (c *Config) AppsDomain() string { return "apps." + c.BaseDomain }

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}
