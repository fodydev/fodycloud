// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/health"
	sp "github.com/fodydev/fodycloud/internal/statuspage"
)

// The snapshot follows the servers' heartbeats and reports, keeps a daily
// history, and shows the admins' incidents; students see the notices of
// their regions; admins get the diagnostics.
func TestStatusDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC() // the database's now() too (last_seen, created_at)
	s.Now = func() time.Time { return now }
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t } // not status_test.go's fixed clock
	s.AppsDNS, s.StatusPage, s.MailEnabled = true, true, true
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	admin := &auth.Admin{ID: 0}
	mustExec(t, s, `UPDATE regions SET label='Europe' WHERE name='eu'`)
	mustExec(t, s, `UPDATE nodes SET public_ip='203.0.113.10' WHERE is_primary`)
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon'), ('za', 'No servers')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip, last_seen) VALUES ('cm-1', 'cm', '203.0.113.12', now())`)
	report := health.Report{At: now, DiskPercent: 40, MemoryPercent: 50, AppsDB: yes(), BackupOK: ago(time.Hour)}
	for _, n := range []string{"eu-1", "cm-1"} {
		if err := s.RecordHealth(ctx, n, report); err != nil {
			t.Fatal(err)
		}
	}
	// A build queued 20 minutes ago in cm.
	cmApp := newApp(t, s, "on-cm", "cm-1")
	newApp(t, s, "on-eu", "")
	mustExec(t, s, `INSERT INTO deployments(app_id, kind, node, created_at) VALUES ($1, 'build', 'cm-1', now() - interval '20 minutes')`, cmApp)

	snap, err := s.ComputeStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status() != snap {
		t.Error("the snapshot isn't kept")
	}
	if len(snap.Regions) != 2 || snap.Regions[0].Name != "eu" || snap.Regions[1].Name != "cm" {
		t.Fatalf("regions %+v: want eu then cm (za has no server)", snap.Regions)
	}
	if c := component(t, *snap, "cm", "builds"); c.Status != sp.Degraded || !strings.Contains(c.Detail, "1 build waiting") {
		t.Errorf("cm builds: %s %q", c.Status, c.Detail)
	}
	if c := component(t, *snap, "eu", "backups"); c.Status != sp.Operational {
		t.Errorf("eu backups: %s %q", c.Status, c.Detail)
	}
	if h := component(t, *snap, "eu", "hosting").History; len(h) != 90 || h[89].Date != now.Format("2006-01-02") || h[89].Status != sp.Operational || h[0].Status != sp.Unknown {
		t.Errorf("history: %d days, last %+v", len(h), h[len(h)-1])
	}
	if len(snap.Copies) != 1 || snap.Copies[0].URL != "https://cm-1.status.apps.fodycloud.example/" || snap.Copies[0].Region != "Cameroon" {
		t.Errorf("copies %+v", snap.Copies)
	}
	zone, err := s.AppsZone(ctx)
	if err != nil || zone["cm-1.status"] != "203.0.113.12" || zone["eu-1.status"] != "203.0.113.10" {
		t.Errorf("zone %v: want the status copies", zone)
	}

	// cm-1 goes silent: its hosting is down, its last backup still counts.
	mustExec(t, s, `UPDATE nodes SET last_seen = now() - interval '3 minutes', health_at = now() - interval '3 minutes' WHERE name='cm-1'`)
	if snap, err = s.ComputeStatus(ctx); err != nil {
		t.Fatal(err)
	}
	if c := component(t, *snap, "cm", "hosting"); c.Status != sp.Down || snap.Status != sp.Down {
		t.Errorf("cm-1 silent: hosting %s, overall %s", c.Status, snap.Status)
	}
	if c := component(t, *snap, "cm", "backups"); c.Status != sp.Operational {
		t.Errorf("cm-1 silent: backups %s (its last report)", c.Status)
	}
	var up, down int
	if err := s.DB.QueryRow(ctx, `SELECT up, down FROM status_daily WHERE day=$1::date AND region='cm' AND component='hosting'`,
		now.Format("2006-01-02")).Scan(&up, &down); err != nil || up != 1 || down != 1 {
		t.Errorf("today's cm hosting counts: up %d, down %d, %v", up, down, err)
	}
	mustExec(t, s, `INSERT INTO status_daily(day, region, component, up) VALUES ($1::date - 90, 'eu', 'hosting', 5)`, now.Format("2006-01-02"))
	if _, err := s.ComputeStatus(ctx); err != nil {
		t.Fatal(err)
	}
	var old int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM status_daily WHERE day < $1::date - 89`, now.Format("2006-01-02")).Scan(&old); err != nil || old != 0 {
		t.Errorf("days older than 90 kept: %d %v", old, err)
	}
	mustExec(t, s, `UPDATE nodes SET last_seen = now(), health_at = now() WHERE name='cm-1'`)

	// Incidents: admins only, validated.
	student := &auth.User{ID: 1}
	if _, err := s.CreateIncident(ctx, nil, NewIncident{Kind: "incident", Title: "x", Impact: "down", Body: "x"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a non-admin posted an incident: %v", err)
	}
	for _, bad := range []NewIncident{
		{Kind: "outage", Title: "x", Impact: "down", Body: "x"},
		{Kind: "incident", Title: "", Impact: "down", Body: "x"},
		{Kind: "incident", Title: "x", Impact: "maintenance", Body: "x"},
		{Kind: "incident", Title: "x", Impact: "down", Body: " "},
		{Kind: "incident", Title: "x", Impact: "down", Body: "x", Status: "scheduled"},
		{Kind: "incident", Title: "x", Impact: "down", Body: "x", Regions: []string{"mars"}},
		{Kind: "maintenance", Title: "x", Body: "x"},
		{Kind: "maintenance", Title: "x", Body: "x", StartsAt: ago(0), EndsAt: ago(time.Hour)},
	} {
		var inv *InvalidError
		if _, err := s.CreateIncident(ctx, admin, bad); !errors.As(err, &inv) {
			t.Errorf("CreateIncident(%+v) = %v, want invalid", bad, err)
		}
	}
	counted := func() (n int) {
		t.Helper()
		mustQuery(t, s, `SELECT COALESCE(sum(up + degraded + down + maintenance), 0) FROM status_daily`, &n)
		return n
	}
	before := counted()
	id, err := s.CreateIncident(ctx, admin, NewIncident{Kind: "incident", Title: "Builds stalled in Cameroon", Impact: "degraded",
		Regions: []string{"cm"}, Body: "We're looking into it."})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddIncidentUpdate(ctx, admin, id, "identified", "A full disk."); err != nil {
		t.Fatal(err)
	}
	if n := counted(); n != before {
		t.Errorf("posting an incident counted %d more snapshots in the history", n-before)
	}
	// Posting recomputes the snapshot at once.
	if snap = s.Status(); len(snap.Incidents) != 1 || snap.Incidents[0].Status != "identified" || !slices.Equal(snap.Incidents[0].Regions, []string{"Cameroon"}) {
		t.Fatalf("incidents %+v", snap.Incidents)
	}
	// Students with an app in cm see it; others don't.
	var cmUser, euUser int64
	mustQuery(t, s, `SELECT user_id FROM apps WHERE name='on-cm'`, &cmUser)
	mustQuery(t, s, `SELECT user_id FROM apps WHERE name='on-eu'`, &euUser)
	notices := func(uid int64) int {
		t.Helper()
		list, err := s.ActiveNotices(ctx, &auth.User{ID: uid})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if notices(cmUser) != 1 || notices(euUser) != 0 || notices(student.ID+9999) != 0 {
		t.Errorf("notices: cm %d, eu %d, none %d; want 1, 0, 0", notices(cmUser), notices(euUser), notices(student.ID+9999))
	}
	if err := s.AddIncidentUpdate(ctx, admin, id, "scheduled", "x"); err == nil {
		t.Error("a maintenance status was accepted for an incident")
	}
	if err := s.AddIncidentUpdate(ctx, admin, id+100, "resolved", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown incident: %v", err)
	}
	if err := s.AddIncidentUpdate(ctx, nil, id, "resolved", "x"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a non-admin updated an incident: %v", err)
	}
	if err := s.AddIncidentUpdate(ctx, admin, id, "resolved", "Fixed: a full disk."); err != nil {
		t.Fatal(err)
	}
	if err := s.AddIncidentUpdate(ctx, admin, id, "monitoring", "x"); err == nil {
		t.Error("a resolved incident was updated")
	}
	if snap = s.Status(); len(snap.Incidents) != 1 || !snap.Incidents[0].Resolved() || len(snap.Incidents[0].Updates) != 3 ||
		snap.Incidents[0].Updates[0].Status != "resolved" || notices(cmUser) != 0 {
		t.Errorf("after resolving: %+v", snap.Incidents)
	}

	// A platform-wide maintenance tomorrow: everyone sees it from a day before.
	starts, ends := now.Add(20*time.Hour), now.Add(22*time.Hour)
	if _, err := s.CreateIncident(ctx, admin, NewIncident{Kind: "maintenance", Title: "Database upgrade", Body: "Short interruptions.",
		StartsAt: &starts, EndsAt: &ends}); err != nil {
		t.Fatal(err)
	}
	if notices(cmUser) != 1 || notices(euUser) != 1 {
		t.Error("a platform-wide maintenance isn't shown to everyone")
	}
	list, err := s.Incidents(ctx, admin)
	if err != nil || len(list) != 2 || list[0].Kind != "maintenance" {
		t.Errorf("admin incident list: %+v %v", list, err)
	}
	if _, err := s.Incidents(ctx, nil); !errors.Is(err, ErrForbidden) {
		t.Error("a non-admin listed incidents")
	}

	// Diagnostics: problems in words, stuck jobs, the outbox.
	bad := health.Report{At: now, DiskPercent: 91, MemoryPercent: 20, AppsDB: no(), DNS: no(), Restarting: []string{"on-cm"},
		CertExpiry: ago(-48 * time.Hour)}
	if err := s.RecordHealth(ctx, "cm-1", bad); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `INSERT INTO email_outbox(to_addr, subject, body, attempts) VALUES ('a@b.c', 's', 'b', 4)`)
	// Running jobs, with the default timeouts (builds 15 min, copies 30):
	// stuck past their own deadline and 5 minutes, so a 40-minute move is
	// still fine, a 40-minute build and a 55-minute move aren't.
	var euApp int64
	mustQuery(t, s, `SELECT id FROM apps WHERE name='on-eu'`, &euApp)
	// (One active move per app: the 40-minute one is on-cm's.)
	for _, j := range []struct {
		app  int64
		kind string
		mins int
	}{{euApp, "build", 24}, {euApp, "build", 40}, {cmApp, "move", 40}, {euApp, "move", 55}} {
		mustExec(t, s, `INSERT INTO deployments(app_id, kind, status, started_at, node) VALUES ($1, $2, 'building', $3, (SELECT node FROM apps WHERE id=$1))`,
			j.app, j.kind, now.Add(-time.Duration(j.mins)*time.Minute))
	}
	d, err := s.AdminStatus(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var cm *ServerHealth
	for i := range d.Servers {
		if d.Servers[i].Name == "cm-1" {
			cm = &d.Servers[i]
		}
	}
	if cm == nil || cm.Health == nil {
		t.Fatalf("servers %+v", d.Servers)
	}
	got := strings.Join(cm.Problems, "; ")
	for _, want := range []string{"disk 91% full", "PostgreSQL doesn't answer", "DNS doesn't answer", "restarting in a loop: on-cm",
		"a certificate expires", "no backup recorded"} {
		if !strings.Contains(got, want) {
			t.Errorf("problems %q lack %q", got, want)
		}
	}
	var stuck []string
	for _, j := range d.Stuck {
		stuck = append(stuck, fmt.Sprintf("%s %s %s %s", j.App, j.Node, j.Kind, now.Sub(j.Since).Round(time.Minute)))
	}
	if want := []string{"on-cm cm-1 build 20m0s", "on-eu eu-1 build 40m0s", "on-eu eu-1 move 55m0s"}; d.Outbox.Pending != 1 || d.Outbox.Failing != 1 || !slices.Equal(stuck, want) {
		t.Errorf("outbox %+v, stuck %q, want %q", d.Outbox, stuck, want)
	}
	if _, err := s.AdminStatus(ctx, nil); !errors.Is(err, ErrForbidden) {
		t.Error("a non-admin read the diagnostics")
	}
}

func mustQuery(t *testing.T, s *Service, sql string, dest ...any) {
	t.Helper()
	if err := s.DB.QueryRow(context.Background(), sql).Scan(dest...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
