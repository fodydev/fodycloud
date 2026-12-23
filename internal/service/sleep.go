// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/plans"
)

// RunningApp is an app the monitor watches.
type RunningApp struct {
	Name              string
	Node              string // never "": the primary node's name for apps with no node
	SleepAfterMinutes int
	Plan              plans.Plan
}

// RunningApps lists running apps with their owner's plan.
func (s *Service) RunningApps(ctx context.Context) ([]RunningApp, error) {
	rows, err := s.DB.Query(ctx, `SELECT a.name, a.user_id, a.node, a.memory
		FROM apps a WHERE a.status='running'`)
	if err != nil {
		return nil, err
	}
	type row struct {
		name string
		user int64
		node string
		size string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.name, &x.user, &x.node, &x.size)
	})
	if err != nil {
		return nil, err
	}
	out := make([]RunningApp, 0, len(list))
	for _, x := range list {
		p, err := s.PlanFor(ctx, x.user)
		if err != nil {
			return nil, err
		}
		out = append(out, RunningApp{Name: x.name, Node: x.node, SleepAfterMinutes: p.SleepAfterMinutes, Plan: p.ForApp(x.size)})
	}
	return out, nil
}

// SleepApp stops an idle app; it wakes on the next request.
func (s *Service) SleepApp(ctx context.Context, name string) error {
	tag, err := s.DB.Exec(ctx, `UPDATE apps SET status='sleeping', updated_at=now() WHERE name=$1 AND status='running'`, name)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	s.Log.Info("app sleeping (idle)", "app", name)
	return s.rt(ctx, name).Stop(ctx, name)
}

// WakeApp starts a sleeping app. It returns the app's status, or ErrNotFound.
func (s *Service) WakeApp(ctx context.Context, name string) (string, error) {
	var status string
	var id int64
	err := s.DB.QueryRow(ctx, `SELECT id, status FROM apps WHERE name=$1`, name).Scan(&id, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	// Moving: stopped on its old server while its data is copied, which
	// must not start it again (the new one serves it once DNS follows).
	if s.moving(ctx, id) {
		return "moving", nil
	}
	if status != "sleeping" {
		return status, nil
	}
	if _, err := s.rt(ctx, name).Start(ctx, name); err != nil {
		return status, err
	}
	_, err = s.DB.Exec(ctx, `UPDATE apps SET status='running', updated_at=now() WHERE name=$1 AND status='sleeping'`, name)
	s.Log.Info("app woken up", "app", name)
	return "waking", err
}

// LocalWakes lists the apps a node's agent may wake by itself while the
// control plane can't be reached: its own sleeping apps (not moving, their
// owner not suspended), by host (the app's name and its verified custom
// domains). The control plane stays the authority: it publishes the list,
// and checks each wake when the agent reports it (ReportLocalWakes).
func (s *Service) LocalWakes(ctx context.Context, node string) (map[string]string, error) {
	rows, err := s.DB.Query(ctx, `SELECT a.name, d.hostname FROM apps a
		JOIN users u ON u.id = a.user_id
		LEFT JOIN domains d ON d.app_id = a.id AND d.verified
		WHERE a.node=$1 AND a.status='sleeping' AND u.banned_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM deployments m WHERE m.app_id=a.id AND m.kind='move'
			AND m.status IN ('queued','building','deploying'))`, node)
	if err != nil {
		return nil, err
	}
	hosts := map[string]string{}
	var name string
	var domain *string
	_, err = pgx.ForEachRow(rows, []any{&name, &domain}, func() error {
		hosts[s.Deployer.Hostname(name)] = name
		if domain != nil {
			hosts[*domain] = name
		}
		return nil
	})
	return hosts, err
}

// ReportLocalWakes records the apps a node's agent woke by itself: running
// again, unless the app changed meanwhile (stopped, suspended, deleted or
// moved): then it's stopped again on that node.
func (s *Service) ReportLocalWakes(ctx context.Context, node string, apps []string) error {
	var errs []error
	for _, name := range apps {
		var status string
		err := s.DB.QueryRow(ctx, `UPDATE apps a SET status = CASE WHEN a.status='sleeping' AND u.banned_at IS NULL THEN 'running' ELSE a.status END,
				updated_at = now()
			FROM users u WHERE u.id = a.user_id AND a.name=$1 AND a.node=$2
			RETURNING CASE WHEN u.banned_at IS NOT NULL THEN 'suspended' ELSE a.status END`, name, node).Scan(&status)
		switch {
		case err == nil && status == "running":
			s.Log.Info("app woken up by its server", "app", name, "node", node)
			continue
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			errs = append(errs, err)
			continue
		}
		// Not this node's running app any more: stop the copy it started.
		s.Log.Warn("app woken by its server while it shouldn't run: stopping it", "app", name, "node", node, "status", status)
		rt, err := s.Runtimes.For(node)
		if err == nil {
			err = rt.Stop(ctx, name)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
