// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/logstats"
)

// PlatformStats is what the platform's monitoring scrapes (GET
// /v1/admin/metrics, Prometheus' text format): the job queue, recent jobs,
// the servers' agents, the email outbox and the apps. Each scrape reads
// them afresh; nothing is kept between scrapes.
type PlatformStats struct {
	// Active jobs (queued, building, deploying) by kind and status.
	Jobs []JobCount
	// OldestQueued is how long the oldest queued job has waited (0: none).
	OldestQueued time.Duration
	// Finished: jobs that ended in the last hour, by kind and status, with
	// their average duration (start to end).
	Finished []JobCount
	Apps     map[string]int // apps by status
	Users    int
	Nodes    []NodeMetrics
	// Outbox: emails not sent yet, those that failed at least once, and
	// how long the oldest has waited.
	OutboxPending, OutboxFailing int
	OutboxOldest                 time.Duration
	// Certificates of the queue (certs.go), by kind and state (valid,
	// pending, rate_limited, expired), and when the wildcard expires (zero:
	// none issued).
	Certs          []CertCount
	WildcardExpiry time.Time
	// LogErrors counts this process's error log lines since it started, by
	// component (logstats): a rate to alert on, read from memory.
	LogErrors map[string]int64
}

// JobCount counts jobs of one kind and status.
type JobCount struct {
	Kind, Status string
	N            int
	AvgSeconds   float64 // Finished only
}

// NodeMetrics is one server.
type NodeMetrics struct {
	Name, Region, Status string
	Primary              bool
	// LastSeen is the agent's last heartbeat (zero: never, or the primary).
	LastSeen time.Time
	// LastPoll is its last long poll, from the hub's memory (zero: none
	// since the control plane started).
	LastPoll time.Time
	Apps     int
}

// PlatformMetrics reads the platform's own metrics (not the apps', see
// AppMetrics).
func (s *Service) PlatformMetrics(ctx context.Context, a *auth.Admin) (*PlatformStats, error) {
	if err := requireAdmin(a); err != nil {
		return nil, err
	}
	m := &PlatformStats{Apps: map[string]int{}, LogErrors: logstats.Errors()}
	rows, err := s.DB.Query(ctx, `SELECT kind, status, count(*) FROM deployments
		WHERE status IN ('queued','building','deploying') GROUP BY 1, 2 ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	var j JobCount
	if _, err := pgx.ForEachRow(rows, []any{&j.Kind, &j.Status, &j.N}, func() error {
		m.Jobs = append(m.Jobs, j)
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = s.DB.Query(ctx, `SELECT kind, status, count(*),
			COALESCE(avg(EXTRACT(EPOCH FROM finished_at - COALESCE(started_at, created_at))), 0)::float8
		FROM deployments WHERE finished_at > now() - interval '1 hour' GROUP BY 1, 2 ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	if _, err := pgx.ForEachRow(rows, []any{&j.Kind, &j.Status, &j.N, &j.AvgSeconds}, func() error {
		m.Finished = append(m.Finished, j)
		return nil
	}); err != nil {
		return nil, err
	}
	var oldest, outboxOldest float64
	if err := s.DB.QueryRow(ctx, `SELECT
			COALESCE((SELECT EXTRACT(EPOCH FROM now() - min(created_at)) FROM deployments WHERE status='queued'), 0)::float8,
			(SELECT count(*) FROM users),
			(SELECT count(*) FROM email_outbox WHERE sent_at IS NULL),
			(SELECT count(*) FROM email_outbox WHERE sent_at IS NULL AND attempts > 0),
			COALESCE((SELECT EXTRACT(EPOCH FROM now() - min(created_at)) FROM email_outbox WHERE sent_at IS NULL), 0)::float8`).
		Scan(&oldest, &m.Users, &m.OutboxPending, &m.OutboxFailing, &outboxOldest); err != nil {
		return nil, err
	}
	m.OldestQueued = time.Duration(oldest * float64(time.Second))
	m.OutboxOldest = time.Duration(outboxOldest * float64(time.Second))
	rows, err = s.DB.Query(ctx, `SELECT kind, CASE
			WHEN status = 'issued' AND not_after > now() THEN 'valid'
			WHEN status = 'issued' THEN 'expired'
			WHEN rate_limited THEN 'rate_limited'
			ELSE 'pending' END, count(*)
		FROM certificates GROUP BY 1, 2 ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	if m.Certs, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (CertCount, error) {
		var c CertCount
		return c, r.Scan(&c.Kind, &c.State, &c.N)
	}); err != nil {
		return nil, err
	}
	var exp *time.Time
	if err := s.DB.QueryRow(ctx, `SELECT max(not_after) FROM certificates WHERE kind = 'wildcard' AND status = 'issued'`).Scan(&exp); err != nil {
		return nil, err
	}
	if exp != nil {
		m.WildcardExpiry = *exp
	}
	rows, err = s.DB.Query(ctx, `SELECT status, count(*) FROM apps GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	var st string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&st, &n}, func() error {
		m.Apps[st] = n
		return nil
	}); err != nil {
		return nil, err
	}
	var polls map[string]time.Time
	if s.AgentPolls != nil {
		polls = s.AgentPolls()
	}
	rows, err = s.DB.Query(ctx, `SELECT n.name, n.region, n.status, n.is_primary, n.last_seen,
			(SELECT count(*) FROM apps a WHERE a.node = n.name)
		FROM nodes n ORDER BY n.name`)
	if err != nil {
		return nil, err
	}
	var nm NodeMetrics
	var seen *time.Time
	_, err = pgx.ForEachRow(rows, []any{&nm.Name, &nm.Region, &nm.Status, &nm.Primary, &seen, &nm.Apps}, func() error {
		x := nm
		if seen != nil {
			x.LastSeen = *seen
		}
		x.LastPoll = polls[x.Name]
		m.Nodes = append(m.Nodes, x)
		return nil
	})
	return m, err
}

// CertCount counts the queue's certificates of a kind in a state.
type CertCount struct {
	Kind, State string
	N           int
}
