// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/fodydev/fodycloud/internal/deployer"
)

func (r *removalsOn) Stop(_ context.Context, app string) error { return r.note("stop " + app) }

// A node's agent may wake only its own sleeping apps (not moving, their
// owner not suspended), and the control plane checks each wake it reports:
// running again, or stopped when the app changed meanwhile.
func TestLocalWakesDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	rec := &removals{}
	s.Runtimes = rec
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('cm-1', 'cm', '203.0.113.12')`)
	for _, n := range []string{"shop", "banned", "moving", "awake", "stopped"} {
		newApp(t, s, n, "cm-1")
	}
	newApp(t, s, "elsewhere", "eu-1")
	mustExec(t, s, `UPDATE apps SET status='sleeping' WHERE name IN ('shop','banned','moving','elsewhere','stopped')`)
	mustExec(t, s, `UPDATE apps SET status='running' WHERE name='awake'`)
	mustExec(t, s, `UPDATE users SET banned_at=now() WHERE email='banned@test.internal'`)
	mustExec(t, s, `INSERT INTO deployments(app_id, kind, status, node, from_node)
		SELECT id, 'move', 'building', 'eu-1', 'cm-1' FROM apps WHERE name='moving'`)
	mustExec(t, s, `INSERT INTO domains(app_id, hostname, verified) SELECT id, 'shop.example.org', TRUE FROM apps WHERE name='shop'`)
	mustExec(t, s, `INSERT INTO domains(app_id, hostname, verified) SELECT id, 'unverified.example.org', FALSE FROM apps WHERE name='shop'`)

	hosts, err := s.LocalWakes(ctx, "cm-1")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"shop.apps.fodycloud.example": "shop", "shop.example.org": "shop", "stopped.apps.fodycloud.example": "stopped"}
	if !maps.Equal(hosts, want) {
		t.Errorf("wakeable %v, want %v", hosts, want)
	}

	// Meanwhile "stopped" was stopped by its student, and "banned" is
	// reported though it wasn't on the list.
	mustExec(t, s, `UPDATE apps SET status='stopped' WHERE name='stopped'`)
	if err := s.ReportLocalWakes(ctx, "cm-1", []string{"shop", "stopped", "banned", "elsewhere", "gone"}); err != nil {
		t.Fatal(err)
	}
	status := func(name string) string {
		var st string
		if err := s.DB.QueryRow(ctx, `SELECT status FROM apps WHERE name=$1`, name).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if got := status("shop"); got != "running" {
		t.Errorf("shop is %s, want running", got)
	}
	for _, n := range []string{"banned", "elsewhere"} {
		if got := status(n); got != "sleeping" {
			t.Errorf("%s is %s, want sleeping still", n, got)
		}
	}
	got := rec.on("cm-1")
	slices.Sort(got)
	if want := []string{"stop banned", "stop elsewhere", "stop gone", "stop stopped"}; !slices.Equal(got, want) {
		t.Errorf("stopped on cm-1: %v, want %v", got, want)
	}
}
