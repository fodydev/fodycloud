// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/plans"
)

// Moving an app to another server (and region): a deployment of kind
// "move", run by the worker of the new server (internal/worker/move.go).
// The app is built there first while the old server keeps serving it, then
// stopped, its volume and database copied, started on the new server, and
// apps.node switched (CompleteMove). Its cache starts empty.

// DefaultMoveTimeout bounds a move after its build: the copy of its data,
// the DNS wait and the deploy.
const DefaultMoveTimeout = 30 * time.Minute

// MoveEvery is how often one app can move.
const MoveEvery = time.Hour

// MoveApp moves one of the student's apps to another region (a server of
// that region chosen like for a new app). confirm must repeat the app's
// name: the app stops while its data is copied.
func (s *Service) MoveApp(ctx context.Context, u *auth.User, name, region, confirm string) (*Deployment, error) {
	if err := requireWrite(u); err != nil {
		return nil, err
	}
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	if confirm != name {
		return nil, invalid("confirmation does not match the app name")
	}
	open, err := s.OpenRegions(ctx)
	if err != nil {
		return nil, err
	}
	if len(open) < 2 && (len(open) == 0 || open[0].Name == a.Region) {
		return nil, invalid("there is no other region to move the app to")
	}
	if region == a.Region {
		return nil, invalid("the app is already in this region")
	}
	if err := s.movable(ctx, a, true); err != nil {
		return nil, err
	}
	// After the checks: a refused move doesn't count against the build rate.
	if err := s.canBuild(u); err != nil {
		return nil, err
	}
	node, err := s.placeApp(ctx, s.DB, region)
	if err != nil {
		return nil, err
	}
	d, err := s.enqueueMove(ctx, a.ID, node)
	if err == nil {
		s.Log.Info("app move requested", "app", a.Name, "to", node)
	}
	return d, err
}

// AdminMoveApp moves any app to a given active server, in any region (open
// or closed): to empty a drained server, for example.
func (s *Service) AdminMoveApp(ctx context.Context, adm *auth.Admin, name, node string) (*Deployment, error) {
	if err := requireAdmin(adm); err != nil {
		return nil, err
	}
	a, err := scanApp(s.DB.QueryRow(ctx, `SELECT `+appColumns+` FROM apps a WHERE a.name=$1`, name))
	if err != nil {
		return nil, err
	}
	var status string
	var current bool
	err = s.DB.QueryRow(ctx, `SELECT n.status, `+onNode("(SELECT node FROM apps WHERE id=$2)", 1)+`
		FROM nodes n WHERE n.name=$1`, node, a.ID).Scan(&status, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalid("unknown server %q", node)
	}
	if err != nil {
		return nil, err
	}
	if current {
		return nil, invalid("the app already runs on %s", node)
	}
	if status != "active" {
		return nil, invalid("the server %s is draining: it takes no apps", node)
	}
	if err := s.movable(ctx, a, false); err != nil {
		return nil, err
	}
	d, err := s.enqueueMove(ctx, a.ID, node)
	if err == nil {
		s.Log.Info("app move requested by an admin", "app", a.Name, "to", node, "admin", adm.ID)
		s.mailAdminMove(ctx, a, node)
	}
	return d, err
}

// mailAdminMove tells the student that the team moves their app (the terms
// promise it); a move they asked for needs no email.
func (s *Service) mailAdminMove(ctx context.Context, a *App, node string) {
	var email, region string
	var stops bool
	if err := s.DB.QueryRow(ctx, `SELECT u.email, r.label,
		EXISTS (SELECT 1 FROM app_services WHERE app_id=$1 AND kind IN ('volume', 'postgres'))
		FROM apps a JOIN users u ON u.id=a.user_id, nodes n JOIN regions r ON r.name=n.region
		WHERE a.id=$1 AND n.name=$2`, a.ID, node).Scan(&email, &region, &stops); err != nil {
		s.Log.Error("email of an admin's move", "app", a.Name, "err", err)
		return
	}
	s.mail(ctx, email, "app-moved-by-admin", map[string]any{"App": a.Name, "Region": region, "Stops": stops})
}

// movable checks that an app can move now; students' apps move once an
// hour (hourly), admins' moves (emptying a server) don't count.
func (s *Service) movable(ctx context.Context, a *App, hourly bool) error {
	if a.currentDepl == nil || !a.StackConfirmed {
		return invalid("deploy the app before moving it")
	}
	var busy bool
	var last *time.Time
	if err := s.DB.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM deployments WHERE app_id=$1 AND status IN ('queued','building','deploying')),
		(SELECT max(created_at) FROM deployments WHERE app_id=$1 AND kind='move' AND status NOT IN ('cancelled','failed'))`, a.ID).
		Scan(&busy, &last); err != nil {
		return err
	}
	if busy {
		return invalid("wait for the app's current deployment to finish, then move it")
	}
	if hourly && last != nil && time.Since(*last) < MoveEvery {
		return &QuotaError{Msg: fmt.Sprintf("an app can move once an hour: try again in %s",
			FormatDuration(time.Until(last.Add(MoveEvery)).Round(time.Minute)))}
	}
	return nil
}

// enqueueMove queues the move of an app to node.
func (s *Service) enqueueMove(ctx context.Context, appID int64, node string) (*Deployment, error) {
	var id int64
	err := s.DB.QueryRow(ctx, `INSERT INTO deployments(app_id, kind, node, from_node)
		SELECT id, 'move', $2, COALESCE(node, (SELECT name FROM nodes WHERE is_primary)) FROM apps WHERE id=$1
			AND NOT EXISTS (SELECT 1 FROM deployments WHERE app_id=$1 AND status IN ('queued','building','deploying'))
		RETURNING id`, appID, node).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) { // a deployment was queued meanwhile
		return nil, invalid("wait for the app's current deployment to finish, then move it")
	}
	if err != nil {
		return nil, err
	}
	return s.deployment(ctx, appID, id)
}

// moving reports whether a move of the app is under way.
func (s *Service) moving(ctx context.Context, appID int64) bool {
	var on bool
	err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE app_id=$1 AND kind='move'
		AND status IN ('queued','building','deploying'))`, appID).Scan(&on)
	return err != nil || on
}

var errMoving = &InvalidError{Msg: "the app is moving to another region: wait for the move to finish"}

// MoveStorage is what a move copies and recreates on the new server.
type MoveStorage struct {
	Plan     plans.Plan
	Volume   bool
	DB       bool
	DBSecret string
	// Cache: the app has a cache (started empty on the new server).
	Cache       bool
	CacheSecret string
}

// MoveStorageOf returns the storage of a moving app.
func (s *Service) MoveStorageOf(ctx context.Context, j *Job) (MoveStorage, error) {
	var m MoveStorage
	p, err := s.PlanFor(ctx, j.UserID)
	if err != nil {
		return m, err
	}
	m.Plan = p
	rows, err := s.serviceRows(ctx, j.AppID)
	if err != nil {
		return m, err
	}
	for _, r := range rows {
		switch r.kind {
		case "volume":
			m.Volume = true
		case "postgres":
			m.DB, m.DBSecret = true, r.secret
		case "valkey":
			m.Cache, m.CacheSecret = true, r.secret
		}
	}
	if m.Plan.VolumeSize == "" {
		m.Plan.VolumeSize = "1g"
	}
	if m.Plan.CacheMemory == "" {
		m.Plan.CacheMemory = "32m"
	}
	if m.Plan.DBConnections <= 0 {
		m.Plan.DBConnections = 5
	}
	return m, nil
}

// CompleteMove switches a moved app to its new server, which serves it
// already: apps.node (so its DNS name, operations and later deployments),
// the deployments queued meanwhile, and the move's outcome (like FinishJob).
func (s *Service) CompleteMove(ctx context.Context, j *Job) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	node := `(SELECT node FROM deployments WHERE id=$2)`
	for _, q := range []string{
		`UPDATE apps SET node=` + node + `, status='running', current_deployment_id=$2, updated_at=now() WHERE id=$1`,
		`UPDATE deployments SET node=` + node + ` WHERE app_id=$1 AND status='queued'`,
		`UPDATE deployments SET status='superseded' WHERE app_id=$1 AND status='running' AND id<>$2`,
		`UPDATE deployments SET status='running', finished_at=now() WHERE app_id=$1 AND id=$2`,
	} {
		if _, err := tx.Exec(ctx, q, j.AppID, j.DeploymentID); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.hub().publish(j.DeploymentID, LogEvent{Status: "running"})
	return nil
}

// MoveCleanup is a server a move left a copy of an app on: the old server
// after a move, the new one after a failed move.
type MoveCleanup struct {
	DeploymentID int64
	AppID        int64
	AppName      string
	Node         string
}

// PendingMoveCleanups lists the copies that moves to node left behind
// (a server was unreachable, or the control plane restarted meanwhile).
// A server the app runs on again (it moved back) is never listed.
func (s *Service) PendingMoveCleanups(ctx context.Context, node string) ([]MoveCleanup, error) {
	rows, err := s.DB.Query(ctx, `SELECT d.id, a.id, a.name, l.node FROM deployments d JOIN apps a ON a.id=d.app_id,
			LATERAL (SELECT CASE WHEN d.status='failed' THEN d.node ELSE d.from_node END AS node) l
		WHERE d.kind='move' AND d.cleaned_at IS NULL AND d.from_node IS NOT NULL AND d.status IN ('running','superseded','failed')
			AND `+onNode("d.node", 1)+`
			AND l.node <> COALESCE(a.node, (SELECT name FROM nodes WHERE is_primary))
		ORDER BY d.id`, node)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MoveCleanup, error) {
		var m MoveCleanup
		return m, r.Scan(&m.DeploymentID, &m.AppID, &m.AppName, &m.Node)
	})
}

// MoveCleaned records that the copy a move left behind is gone.
func (s *Service) MoveCleaned(ctx context.Context, deploymentID int64) error {
	_, err := s.DB.Exec(ctx, `UPDATE deployments SET cleaned_at=now() WHERE id=$1`, deploymentID)
	return err
}

// InterruptedMoves lists the moves to node left half-done by a restart of
// the control plane (before FailInterrupted marks them failed): the worker
// starts the app again on its old server and empties the new one.
func (s *Service) InterruptedMoves(ctx context.Context, node string) ([]*Job, error) {
	rows, err := s.DB.Query(ctx, `SELECT d.id, a.id, a.name, d.from_node FROM deployments d JOIN apps a ON a.id=d.app_id
		WHERE d.kind='move' AND d.status IN ('building','deploying') AND `+onNode("d.node", 1), node)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Job, error) {
		j := &Job{Kind: "move"}
		return j, r.Scan(&j.DeploymentID, &j.AppID, &j.AppName, &j.FromNode)
	})
}

// cleanMoveSources empties the servers an app being deleted left copies on
// in moves (best effort).
func (s *Service) cleanMoveSources(ctx context.Context, appID int64, app string) {
	rows, err := s.DB.Query(ctx, `SELECT DISTINCT CASE WHEN status='failed' THEN node ELSE from_node END FROM deployments
		WHERE app_id=$1 AND kind='move' AND cleaned_at IS NULL AND from_node IS NOT NULL AND status IN ('running','superseded','failed')
			AND CASE WHEN status='failed' THEN node ELSE from_node END <> COALESCE((SELECT node FROM apps WHERE id=$1), (SELECT name FROM nodes WHERE is_primary))`, appID)
	if err != nil {
		return
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, n := range nodes {
		rt, err := s.Runtime(n)
		if err != nil {
			continue
		}
		rt.Remove(ctx, app)       //nolint:errcheck
		rt.RemoveValkey(ctx, app) //nolint:errcheck
		rt.RemoveVolume(ctx, app) //nolint:errcheck
		rt.DropDB(ctx, appID)     //nolint:errcheck
	}
}
