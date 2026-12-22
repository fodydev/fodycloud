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
)

// Deployment is the public view of a deployment.
type Deployment struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`
	Status     string     `json:"status"`
	CommitSHA  string     `json:"commit_sha,omitempty"`
	Error      string     `json:"error,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// DurationSeconds is how long the deployment ran, once it is finished.
	DurationSeconds *int64 `json:"duration_seconds,omitempty"`
	// Region is where a move (kind "move") takes the app.
	Region string `json:"region,omitempty"`
	image  string
}

// FormatDuration writes a duration for people: 9s, 1m 05s, 1h 02m.
func FormatDuration(d time.Duration) string {
	s := int64(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	default:
		return fmt.Sprintf("%dh %02dm", s/3600, s%3600/60)
	}
}

// mayBuild checks that u may start builds at all (write scope, a verified
// email when SMTP is on), without spending one: callers check it first, so a
// refused request answers why, then call canBuild once the request is valid.
func (s *Service) mayBuild(u *auth.User) error {
	if err := requireWrite(u); err != nil {
		return err
	}
	if s.RequireVerification && !u.EmailVerified {
		return fmt.Errorf("%w: confirm your email address first (check your inbox, or resend the link from the dashboard)", ErrForbidden)
	}
	return nil
}

// canBuild gates everything that starts a build: write scope, confirmed
// email and the per-user build rate.
func (s *Service) canBuild(u *auth.User) error {
	if err := s.mayBuild(u); err != nil {
		return err
	}
	if s.BuildLimiter != nil {
		if ok, wait := s.BuildLimiter.Allow(fmt.Sprint(u.ID)); !ok {
			return &QuotaError{Msg: fmt.Sprintf("too many builds, try again in %s", wait.Round(time.Second))}
		}
	}
	return nil
}

func (s *Service) enqueue(ctx context.Context, appID int64, kind, image string) (*Deployment, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// A stopped app that gets a container again takes room in its plan:
	// checked under the account's lock, and the deployment written below
	// holds the room (service/budget.go).
	if kind == "build" || kind == "restart" || kind == "rollback" {
		var userID int64
		var size string
		var holds bool
		if err := tx.QueryRow(ctx, `SELECT a.user_id, a.memory, `+holdsMemory+` FROM apps a WHERE a.id=$1`, appID).Scan(&userID, &size, &holds); err != nil {
			return nil, err
		}
		if !holds {
			if err := lockUser(ctx, tx, userID); err != nil {
				return nil, err
			}
			if err := s.checkHold(ctx, tx, userID, appID, size); err != nil {
				return nil, err
			}
		}
	}
	// A newer request supersedes deployments that have not started yet.
	if _, err := tx.Exec(ctx, `UPDATE deployments SET status='cancelled', finished_at=now()
		WHERE app_id=$1 AND status='queued'`, appID); err != nil {
		return nil, err
	}
	var id int64
	var name string
	if err := tx.QueryRow(ctx, `WITH a AS (SELECT id, name, node FROM apps WHERE id=$1),
		d AS (INSERT INTO deployments(app_id, kind, image, node) SELECT id, $2, $3, node FROM a RETURNING id)
		SELECT d.id, a.name FROM d, a`,
		appID, kind, image).Scan(&id, &name); err != nil {
		return nil, err
	}
	next := "building"
	if kind == "detect" {
		next = "detecting"
	}
	if _, err := tx.Exec(ctx, `UPDATE apps SET status = CASE WHEN status IN ('failed','review','detecting') THEN $2 ELSE status END,
		updated_at=now() WHERE id=$1`, appID, next); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.event(ctx, "deployment queued", "app", name, "deployment", id, "kind", kind)
	return s.deployment(ctx, appID, id)
}

// Deploy queues a fresh build of the branch head.
func (s *Service) Deploy(ctx context.Context, u *auth.User, name string) (*Deployment, error) {
	if err := s.mayBuild(u); err != nil {
		return nil, err
	}
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	if err := s.checkRepoAllowed(ctx, a); err != nil {
		return nil, err
	}
	if !a.StackConfirmed {
		return nil, invalid("review and confirm the detected stack first")
	}
	if err := s.canBuild(u); err != nil { // after the checks: a refused deploy costs no build
		return nil, err
	}
	return s.enqueue(ctx, a.ID, "build", "")
}

// Restart redeploys the current image with the current configuration
// (environment, domains, plan limits) without rebuilding.
func (s *Service) Restart(ctx context.Context, u *auth.User, name string) (*Deployment, error) {
	if err := requireWrite(u); err != nil {
		return nil, err
	}
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	// Its image is on the server it leaves: a restart queued now would run
	// on the new one without it.
	if s.moving(ctx, a.ID) {
		return nil, errMoving
	}
	if a.Deployment == nil || a.Deployment.image == "" {
		return s.enqueue(ctx, a.ID, "build", "")
	}
	return s.enqueue(ctx, a.ID, "restart", a.Deployment.image)
}

// Rollback redeploys the image of the previous successful deployment.
func (s *Service) Rollback(ctx context.Context, u *auth.User, name string) (*Deployment, error) {
	if err := requireWrite(u); err != nil {
		return nil, err
	}
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	if s.moving(ctx, a.ID) {
		return nil, errMoving
	}
	var image string
	// Images exist only on the server that built them: after a move, only
	// the deployments made on the app's new server can be rolled back to.
	err = s.DB.QueryRow(ctx, `SELECT image FROM deployments WHERE app_id=$1 AND image<>'' AND finished_at IS NOT NULL
		AND status IN ('running','superseded') AND id <> COALESCE($2, 0) AND image <> COALESCE((SELECT image FROM deployments WHERE id=$2), '')
		AND node = (SELECT node FROM apps WHERE id=$1)
		ORDER BY id DESC LIMIT 1`, a.ID, a.currentDepl).Scan(&image)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalid("there is no previous successful deployment to roll back to")
	}
	if err != nil {
		return nil, err
	}
	return s.enqueue(ctx, a.ID, "rollback", image)
}

// ListDeployments lists the latest deployments of an app.
func (s *Service) ListDeployments(ctx context.Context, u *auth.User, name string, limit int) ([]*Deployment, error) {
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	rows, err := s.DB.Query(ctx, `SELECT `+deplColumns+` FROM deployments WHERE app_id=$1 ORDER BY id DESC LIMIT $2`, a.ID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Deployment
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

const deplColumns = `id, kind, status, commit_sha, error, image, created_at, started_at, finished_at,
	CASE WHEN kind='move' THEN COALESCE((SELECT n.region FROM nodes n WHERE n.name=deployments.node), '') ELSE '' END`

func scanDeployment(row pgx.Row) (*Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.Kind, &d.Status, &d.CommitSHA, &d.Error, &d.image, &d.CreatedAt, &d.StartedAt, &d.FinishedAt, &d.Region)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if d.StartedAt != nil && d.FinishedAt != nil {
		secs := int64(d.FinishedAt.Sub(*d.StartedAt).Round(time.Second) / time.Second)
		d.DurationSeconds = &secs
	}
	return &d, err
}

func (s *Service) deployment(ctx context.Context, appID, id int64) (*Deployment, error) {
	return scanDeployment(s.DB.QueryRow(ctx, `SELECT `+deplColumns+` FROM deployments WHERE app_id=$1 AND id=$2`, appID, id))
}

// GetDeployment returns one deployment of the user's app.
func (s *Service) GetDeployment(ctx context.Context, u *auth.User, name string, id int64) (*Deployment, error) {
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return nil, err
	}
	return s.deployment(ctx, a.ID, id)
}
