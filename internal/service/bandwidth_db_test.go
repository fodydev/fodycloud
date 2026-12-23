// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/plans"
)

// The month's bytes come from hourly rows before a day ago and minute rows
// after (never both for one period); warnings go out once per level and
// month, and the app is never stopped, even with an earlier flag.
func TestCheckBandwidthDB(t *testing.T) {
	s := testDB(t)
	c, err := plans.Parse([]byte(`{"plans":{"free":{"cpus":0.5,"memory":"512m","disk":"1G","pids":64,"max_apps":2,"bandwidth_monthly":"1m"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.Plans, s.Now = c, func() time.Time { return now }
	ctx := context.Background()
	var uid, app int64
	if err := s.DB.QueryRow(ctx, `INSERT INTO users(email, password_hash) VALUES ('bw@test.internal', '') RETURNING id`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(ctx, `INSERT INTO apps(user_id, name, repo_url, branch, node, status)
		VALUES ($1, 'big', 'https://codeberg.org/x/y', 'main', 'eu-1', 'running') RETURNING id`, uid).Scan(&app); err != nil {
		t.Fatal(err)
	}
	row := func(res string, ts time.Time, kib int64) {
		t.Helper()
		if _, err := s.DB.Exec(ctx, `INSERT INTO app_metrics(app_id, resolution, ts, cpu_percent, memory_bytes, requests, egress_bytes)
			VALUES ($1, $2, $3, 0, 0, 0, $4)`, app, res, ts, kib<<10); err != nil {
			t.Fatal(err)
		}
	}
	row("hour", time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC), 5000)   // last month
	row("hour", time.Date(2026, 12, 1, 5, 0, 0, 0, time.UTC), 500)      // counted
	row("hour", time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC), 400)    // the minutes below count instead
	row("minute", time.Date(2026, 12, 15, 11, 30, 0, 0, time.UTC), 400) // counted
	row("minute", time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC), 300)   // its hour row counts instead (none here)

	if got, err := s.appBandwidth(ctx, app); err != nil || got != 900<<10 {
		t.Fatalf("appBandwidth = %d, %v; want %d", got, err, 900<<10)
	}
	warned := func() string {
		var w string
		if err := s.DB.QueryRow(ctx, `SELECT bandwidth_warned FROM apps WHERE id=$1`, app).Scan(&w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	check := func(want int, wantWarned string) {
		t.Helper()
		n, err := s.CheckBandwidth(ctx)
		if err != nil || n != want || warned() != wantWarned {
			t.Fatalf("CheckBandwidth = %d, %v, warned %q; want %d, %q", n, err, warned(), want, wantWarned)
		}
	}
	check(1, "2026-12:80") // 900 KB of 1 MB
	check(0, "2026-12:80") // once per level
	// An earlier bandwidth flag today: a second one must not stop the app.
	if _, err := s.DB.Exec(ctx, `INSERT INTO abuse_flags(app_id, app_name, user_id, kind) VALUES ($1, 'big', $2, 'bandwidth')`, app, uid); err != nil {
		t.Fatal(err)
	}
	row("minute", time.Date(2026, 12, 15, 11, 31, 0, 0, time.UTC), 200)
	check(1, "2026-12:100")
	check(0, "2026-12:100")
	var flags int
	var status, action string
	if err := s.DB.QueryRow(ctx, `SELECT count(*), max(action) FROM abuse_flags WHERE app_id=$1 AND kind='bandwidth'`, app).Scan(&flags, &action); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(ctx, `SELECT status FROM apps WHERE id=$1`, app).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if flags != 2 || action != "" || status != "running" {
		t.Errorf("flags %d (action %q), status %s: want a second flag, no action, still running", flags, action, status)
	}
	// A new month starts from zero.
	now = time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	check(0, "2026-12:100")
	if got, _ := s.appBandwidth(ctx, app); got != 0 {
		t.Errorf("January: %d bytes, want 0", got)
	}
}
