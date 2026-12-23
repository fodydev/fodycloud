// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/plans"
)

// The account budget: a plan's memory_total is shared by the account's apps
// that hold memory, each by its size (apps.memory, plans.Plan.ForApp). An
// app holds memory unless it is stopped, and a stopped app holds it again as
// soon as a build, restart or rollback is queued for it: the deployment row
// is written under the same lock as the check, so two requests can't both
// take the last of the budget. Sleeping apps hold their memory, so waking
// one never needs a check.

// holdsMemory is the SQL condition, on apps a, of an app that counts toward
// the budget and the plan's max_apps running apps.
const holdsMemory = `(a.status <> 'stopped' OR EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id
	AND d.kind IN ('build','restart','rollback') AND d.status IN ('queued','building','deploying')))`

// lockUser serialises the budget checks of one account (callers take it
// before any lockApp, never after).
func lockUser(ctx context.Context, tx pgx.Tx, userID int64) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// memoryUse returns the memory held by the account's apps other than
// except (0 = none), and how many apps hold it.
func memoryUse(ctx context.Context, q queryer, p plans.Plan, userID, except int64) (used int64, apps int, err error) {
	rows, err := q.Query(ctx, `SELECT a.memory FROM apps a WHERE a.user_id=$1 AND a.id<>$2 AND `+holdsMemory, userID, except)
	if err != nil {
		return 0, 0, err
	}
	sizes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, 0, err
	}
	for _, size := range sizes {
		used += p.SizeBytes(size)
	}
	return used, len(sizes), nil
}

// checkHold refuses to let one more app hold memory (size: its apps.memory)
// beyond the plan's running apps or memory_total. Call it under lockUser.
func (s *Service) checkHold(ctx context.Context, tx pgx.Tx, userID, appID int64, size string) error {
	info, err := s.planInfo(ctx, userID)
	if err != nil {
		return err
	}
	p := info.Limits
	used, apps, err := memoryUse(ctx, tx, p, userID, appID)
	if err != nil {
		return err
	}
	if apps >= p.MaxApps {
		return &QuotaError{Msg: fmt.Sprintf("the %s plan allows %d running apps; stop one first", info.Plan, p.MaxApps)}
	}
	return budgetError(info.Plan, p, used, p.SizeBytes(size))
}

// budgetError explains why an app of want bytes doesn't fit (nil if it does).
func budgetError(plan string, p plans.Plan, used, want int64) error {
	total := p.MemoryTotalBytes()
	if used+want <= total {
		return nil
	}
	return &QuotaError{Msg: fmt.Sprintf("your apps use %s of the %s plan's %s of memory, and this app needs %s; make an app smaller or stop one",
		HumanBytes(used), plan, HumanBytes(total), HumanBytes(want))}
}

// fittingSize returns the size of a new app: the largest of the plan's
// sizes that fits in what is left ("" when it is the plan's most), or an
// error when even the smallest doesn't.
func fittingSize(plan string, p plans.Plan, used int64) (string, error) {
	sizes := p.Sizes()
	for i := len(sizes) - 1; i >= 0; i-- {
		if n := p.SizeBytes(sizes[i]); used+n <= p.MemoryTotalBytes() {
			if i == len(sizes)-1 {
				return "", nil
			}
			return sizes[i], nil
		}
	}
	if len(sizes) == 0 {
		return "", errors.New("the plan has no sizes")
	}
	return "", budgetError(plan, p, used, p.SizeBytes(sizes[0]))
}

// SetAppSize changes an app's memory (one of its plan's sizes) and CPU
// share. A running or sleeping app gets it at once, without a restart.
func (s *Service) SetAppSize(ctx context.Context, u *auth.User, name, size string) (*App, error) {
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
	info, err := s.PlanInfo(ctx, u)
	if err != nil {
		return nil, err
	}
	p := info.Limits
	size = strings.ToLower(strings.TrimSpace(size))
	if !p.ValidSize(size) {
		return nil, invalid("the size must be one of %s on the %s plan", strings.Join(p.Sizes(), ", "), info.Plan)
	}
	stored := plans.FormatSize(p.SizeBytes(size))
	if p.SizeBytes(size) == p.SizeBytes("") {
		stored = "" // the plan's most: it follows the plan
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := lockUser(ctx, tx, u.ID); err != nil {
		return nil, err
	}
	var holds bool
	if err := tx.QueryRow(ctx, `SELECT `+holdsMemory+` FROM apps a WHERE a.id=$1`, a.ID).Scan(&holds); err != nil {
		return nil, err
	}
	if holds {
		used, _, err := memoryUse(ctx, tx, p, u.ID, a.ID)
		if err != nil {
			return nil, err
		}
		if err := budgetError(info.Plan, p, used, p.SizeBytes(size)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE apps SET memory=$2, updated_at=now() WHERE id=$1`, a.ID, stored); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	// A container that exists takes the new limits now; one that doesn't
	// gets them when it is created.
	if a.Status == "running" || a.Status == "sleeping" {
		if err := s.rt(ctx, a.Name).ApplyLimits(ctx, a.Name, p.ForApp(stored)); err != nil {
			return nil, err
		}
	}
	return s.GetApp(ctx, u, name)
}
