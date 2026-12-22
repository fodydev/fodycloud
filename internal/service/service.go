// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package service holds every business rule of the control plane. The JSON
// API, the dashboard and the MCP server are thin layers over it, so ownership,
// quotas and repository restrictions are enforced in exactly one place.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fodydev/fodycloud/internal/appsdb"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/ratelimit"
	"github.com/fodydev/fodycloud/internal/repo"
	"github.com/fodydev/fodycloud/internal/reqlog"
	"github.com/fodydev/fodycloud/internal/secretbox"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// Errors returned by the service; the HTTP layers map them to status codes.
var (
	ErrNotFound  = errors.New("not found")
	ErrForbidden = errors.New("forbidden")
)

// InvalidError is a user-facing validation error (HTTP 400 / 422).
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalid(format string, a ...any) error { return &InvalidError{Msg: fmt.Sprintf(format, a...)} }

// QuotaError is returned when a plan limit is reached (HTTP 403).
type QuotaError struct{ Msg string }

func (e *QuotaError) Error() string { return e.Msg }

// Service implements the control plane.
type Service struct {
	DB       *pgxpool.Pool
	Plans    *plans.Catalog
	Git      *repo.Git
	Deployer *deployer.Deployer // naming (Hostname, AppsDomain); operations go through Runtimes
	Runtimes Runtimes           // each node's operations (runtime.go)
	AppsDB   *appsdb.Server     // students' PostgreSQL databases (nil = not offered)
	// Secrets seals the students' environment variables and their
	// databases' and caches' passwords in the database (secrets.go).
	Secrets  *secretbox.Box
	Log      *slog.Logger
	PublicIP string
	Now      func() time.Time
	// AppsDNS: the servers answer DNS for the apps' domain (apps_dns), so
	// each node has a latency probe host (PingHost).
	AppsDNS bool
	// ZoneCopies returns, per node agent, when its copy of the apps' DNS
	// zone was current (nodeapi.Hub.ZoneCopies); nil without nodes.
	ZoneCopies func() map[string]time.Time
	// Certs: the control plane gets the apps' certificates (certs.go);
	// Issuer is the ACME client, made on first use (a fake in tests).
	Certs        CertConfig
	Issuer       Issuer
	certMu       sync.Mutex
	certKick     chan struct{}
	certKickOnce sync.Once
	challenges   challenges
	challengeAt  atomic.Int64 // when the last DNS challenge was presented (UnixNano)
	// pointsHereHook replaces the DNS check of custom domains in tests.
	pointsHereHook func(host string) bool
	// AgentPolls returns each node agent's last long poll
	// (nodeapi.Hub.Polls), for the metrics; nil without nodes.
	AgentPolls func() map[string]time.Time
	// StatusPage: status.<domain> is served, and the other servers serve
	// copies at <node>.status.<apps domain> (with AppsDNS).
	StatusPage bool
	// MailEnabled: email is delivered (the status page's Email component).
	MailEnabled bool
	// BuildTimeout and MoveTimeout are the workers' (FC_BUILD_TIMEOUT,
	// FC_MOVE_TIMEOUT): the admin Status page flags jobs running longer.
	BuildTimeout, MoveTimeout time.Duration

	Mail      Mailer
	PublicURL string // dashboard URL, used in email links
	HomeURL   string // home site's URL (the policies), used in email links
	// LegalVersion is the policies' current version (docs.LegalVersion),
	// announced to the students who accepted an earlier one (legal.go).
	LegalVersion string
	// RequireVerification blocks app creation and deploys until the user's
	// email is confirmed (enabled when email delivery is configured).
	RequireVerification bool
	// BuildLimiter bounds build requests per user (nil = unlimited).
	BuildLimiter *ratelimit.Limiter
	// GrantLimiter bounds partner-code attempts per user (nil = unlimited).
	GrantLimiter *ratelimit.Limiter
	// AbandonGrace is the delay between the abandoned-app warning and the stop.
	AbandonGrace time.Duration

	primary PrimaryNode                         // set by RegisterPrimary (nodes.go)
	status  atomic.Pointer[statuspage.Snapshot] // the last ComputeStatus (status.go)

	hubOnce sync.Once
	logs    *logHub // live build-log followers (logstream.go)
}

// Mailer queues templated email (implemented by internal/mail).
type Mailer interface {
	Template(ctx context.Context, to, name string, data any) error
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// mail queues a templated email; delivery happens in the background
// (internal/mail). It never fails a request: errors are logged.
func (s *Service) mail(ctx context.Context, to, template string, data any) {
	if s.Mail == nil {
		return
	}
	if err := s.Mail.Template(ctx, to, template, data); err != nil {
		s.Log.Error("queue email", "template", template, "err", err)
	}
}

// event logs a change a student, an admin or the platform made, at Info,
// with the request's ID when a request made it, so the request's line, this
// one and the job's lines can be followed together. Keys: user_id,
// admin_id, app, deployment, node, reason, err.
func (s *Service) event(ctx context.Context, msg string, attrs ...any) {
	if id := reqlog.ID(ctx); id != "" {
		attrs = append(attrs, "request_id", id)
	}
	s.Log.Info(msg, attrs...)
}
