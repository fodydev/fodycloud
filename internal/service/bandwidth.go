// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// monthOf returns the start of t's calendar month (UTC) and of the next.
func monthOf(t time.Time) (start, next time.Time) {
	t = t.UTC()
	start = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 1, 0)
}

// egressSQL sums app_metrics.egress_bytes from $1 (the month's start): hourly
// rows before $2, a day ago (long rolled up by then), and minute rows after
// it, so no period counts twice. Callers add the app filter and GROUP BY.
const egressSQL = `SELECT app_id, sum(egress_bytes)::bigint FROM app_metrics
	WHERE ((resolution = 'hour' AND ts >= $1 AND ts < $2) OR (resolution = 'minute' AND ts >= greatest($1, $2)))`

// egressSince returns ($1, $2) for egressSQL.
func egressSince(now time.Time) (month, cut time.Time) {
	month, _ = monthOf(now)
	return month, now.UTC().Add(-24 * time.Hour).Truncate(time.Hour)
}

// appBandwidth returns what one app sent this month.
func (s *Service) appBandwidth(ctx context.Context, appID int64) (int64, error) {
	month, cut := egressSince(s.now())
	var id, n int64
	err := s.DB.QueryRow(ctx, egressSQL+` AND app_id = $3 GROUP BY app_id`, month, cut, appID).Scan(&id, &n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// bandwidthLevel is the warning an app has reached: 100, 80 or 0.
func bandwidthLevel(used, limit int64) int {
	switch {
	case limit <= 0:
		return 0
	case used >= limit:
		return 100
	case used*5 >= limit*4:
		return 80
	}
	return 0
}

// warnedLevel reads apps.bandwidth_warned ("2026-12:80") for a month: the
// level already sent that month, else 0.
func warnedLevel(warned, month string) int {
	m, lvl, ok := strings.Cut(warned, ":")
	if !ok || m != month {
		return 0
	}
	n, _ := strconv.Atoi(lvl)
	return n
}

// CheckBandwidth applies each plan's monthly bandwidth (BandwidthMonthly):
// an app that sent 80%, then 100% of it this month gets an email for each,
// once a month; at 100% admins are also alerted (an abuse flag). Nothing is
// stopped. It returns how many warnings were sent.
func (s *Service) CheckBandwidth(ctx context.Context) (int, error) {
	now := s.now()
	month, cut := egressSince(now)
	rows, err := s.DB.Query(ctx, `WITH m AS (`+egressSQL+` GROUP BY app_id)
		SELECT a.id, a.user_id, a.name, u.email, a.bandwidth_warned, m.sum
		FROM m JOIN apps a ON a.id = m.app_id JOIN users u ON u.id = a.user_id
		WHERE m.sum > 0 AND u.banned_at IS NULL`, month, cut)
	if err != nil {
		return 0, err
	}
	type use struct {
		id, userID          int64
		name, email, warned string
		bytes               int64
	}
	apps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (use, error) {
		var u use
		return u, r.Scan(&u.id, &u.userID, &u.name, &u.email, &u.warned, &u.bytes)
	})
	if err != nil {
		return 0, err
	}
	monthKey := month.Format("2006-01")
	_, next := monthOf(now)
	sent := 0
	for _, a := range apps {
		plan, err := s.PlanFor(ctx, a.userID)
		if err != nil {
			return sent, err
		}
		limit := plan.BandwidthBytes()
		level := bandwidthLevel(a.bytes, limit)
		if level == 0 || level <= warnedLevel(a.warned, monthKey) {
			continue
		}
		tag, err := s.DB.Exec(ctx, `UPDATE apps SET bandwidth_warned = $2 WHERE id = $1 AND bandwidth_warned = $3`,
			a.id, fmt.Sprintf("%s:%d", monthKey, level), a.warned)
		if err != nil {
			return sent, err
		}
		if tag.RowsAffected() == 0 {
			continue // another control plane's check got there first
		}
		s.mail(ctx, a.email, "bandwidth-warning", map[string]any{"App": a.name, "Level": level,
			"Used": HumanBytes(a.bytes), "Limit": HumanBytes(limit), "Plan": plan.Name,
			"Reset": next.Format("2 January 2006"), "URL": s.PublicURL + "/apps/" + a.name})
		s.Log.Info("bandwidth warning", "app", a.name, "level", level, "bytes", a.bytes)
		sent++
		if level == 100 {
			detail := fmt.Sprintf("sent %s this month, its plan's monthly bandwidth is %s", HumanBytes(a.bytes), HumanBytes(limit))
			if err := s.FlagAbuse(ctx, a.name, "bandwidth", detail); err != nil {
				return sent, err
			}
		}
	}
	return sent, nil
}
