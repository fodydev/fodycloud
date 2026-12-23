// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/deployer"
)

// The apps' DNS answers each app with its node's IP, the primary's
// included; nodes with no known IP are left to the DNS server's default.
func TestAppsZoneDB(t *testing.T) {
	s := testDB(t)
	s.PublicIP = "203.0.113.99" // the configured fallback
	ctx := context.Background()
	mustExec(t, s, `UPDATE nodes SET public_ip='203.0.113.10' WHERE is_primary`)
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon'), ('et', 'Ethiopia')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('cm-1', 'cm', '203.0.113.12'), ('et-1', 'et', '')`)
	eu := newApp(t, s, "on-eu", "")
	newApp(t, s, "on-eu-named", "eu-1")
	cm := newApp(t, s, "on-cm", "cm-1")
	et := newApp(t, s, "on-et", "et-1")

	zone, err := s.AppsZone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"on-eu": "203.0.113.10", "on-eu-named": "203.0.113.10", "on-cm": "203.0.113.12",
		"eu-1.ping": "203.0.113.10", "cm-1.ping": "203.0.113.12"} // each node's latency probe
	if !maps.Equal(zone, want) {
		t.Fatalf("AppsZone = %v, want %v", zone, want)
	}

	// Custom domains: an apex A record points to the app's own server.
	for _, c := range []struct {
		app  int64
		want string
	}{{eu, "203.0.113.10"}, {cm, "203.0.113.12"}, {et, "203.0.113.99"}} {
		if got := s.appNodeIP(ctx, c.app); got != c.want {
			t.Errorf("appNodeIP(%d) = %s, want %s", c.app, got, c.want)
		}
	}
}

// Students see the regions that take new apps, the control plane's first,
// each with a latency probe; admins close regions and drain servers.
func TestRegionsDB(t *testing.T) {
	s := testDB(t)
	s.AppsDNS = true
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	ctx := context.Background()
	admin := &auth.Admin{ID: 1, Email: "admin@fodycloud.example"}
	mustExec(t, s, `UPDATE nodes SET public_ip='203.0.113.10' WHERE is_primary`)
	mustExec(t, s, `UPDATE regions SET label='Europe' WHERE name='eu'`)
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon'), ('et', 'Ethiopia'), ('za', 'Aardvark land')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('cm-1', 'cm', '203.0.113.12'), ('et-1', 'et', '203.0.113.11')`)
	// za has no server yet: listed, but not offered.

	names := func() []string {
		t.Helper()
		open, err := s.OpenRegions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, g := range open {
			n = append(n, g.Name+"="+g.PingURL)
		}
		return n
	}
	want := []string{"eu=https://eu-1.ping.apps.fodycloud.example/", "cm=https://cm-1.ping.apps.fodycloud.example/",
		"et=https://et-1.ping.apps.fodycloud.example/"}
	if got := names(); !slices.Equal(got, want) {
		t.Fatalf("OpenRegions = %v, want %v", got, want)
	}

	// Only admins change them.
	if err := s.SetRegionStatus(ctx, nil, "cm", "closed"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a non-admin closed a region: %v", err)
	}
	if err := s.SetNodeStatus(ctx, nil, "et-1", "draining"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a non-admin drained a server: %v", err)
	}
	if err := s.SetRegionStatus(ctx, admin, "nowhere", "closed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown region: %v", err)
	}
	if err := s.SetRegionStatus(ctx, admin, "cm", "shut"); err == nil {
		t.Fatal("a bad status was accepted")
	}

	// cm closed, et-1 drained: neither is offered, and placing an app
	// there is refused; the rest still works (the positive control).
	if err := s.SetRegionStatus(ctx, admin, "cm", "closed"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeStatus(ctx, admin, "et-1", "draining"); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, want[:1]) {
		t.Fatalf("after closing cm and draining et-1: %v", got)
	}
	var inv *InvalidError
	if _, err := s.placeApp(ctx, s.DB, "cm"); !errors.As(err, &inv) {
		t.Fatalf("a closed region took an app: %v", err)
	}
	var q *QuotaError
	if _, err := s.placeApp(ctx, s.DB, "et"); !errors.As(err, &q) {
		t.Fatalf("a drained server took an app: %v", err)
	}
	if n, err := s.placeApp(ctx, s.DB, ""); err != nil || n != "eu-1" {
		t.Fatalf("the default region: %s, %v", n, err)
	}
	all, err := s.Regions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range all {
		if g.Name == "cm" && (g.Status != "closed" || g.PingURL != "") {
			t.Errorf("closed region listed as %+v", g)
		}
	}
	if err := s.SetRegionStatus(ctx, admin, "cm", "open"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.placeApp(ctx, s.DB, "cm"); err != nil || n != "cm-1" {
		t.Fatalf("cm reopened: %s, %v", n, err)
	}

	// Servers: the primary is always reachable, an agent when recently heard.
	mustExec(t, s, `UPDATE nodes SET last_seen=now() - interval '10 minutes' WHERE name='et-1'`)
	mustExec(t, s, `UPDATE nodes SET last_seen=now() WHERE name='cm-1'`)
	if _, err := s.Nodes(ctx, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a non-admin listed the servers: %v", err)
	}
	nodes, err := s.Nodes(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	reach := map[string]bool{}
	for _, n := range nodes {
		reach[n.Name] = n.Reachable
	}
	if !maps.Equal(reach, map[string]bool{"eu-1": true, "cm-1": true, "et-1": false}) {
		t.Fatalf("reachable = %v", reach)
	}

	// Without the apps' DNS there are no probes.
	s.AppsDNS = false
	if got := names(); got[0] != "eu=" {
		t.Fatalf("probe without the apps' DNS: %v", got)
	}
}

// apps_on_control_plane = false: the control plane's server stays draining,
// at every start, its region opens only with another server in it, and
// admins can't open it to apps.
func TestNoAppsOnControlPlaneDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	admin := &auth.Admin{ID: 1}
	mustExec(t, s, `UPDATE nodes SET public_ip='203.0.113.10' WHERE is_primary`)
	open := func() []string {
		t.Helper()
		regions, err := s.OpenRegions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range regions {
			names = append(names, r.Name)
		}
		return names
	}
	if got := open(); !slices.Equal(got, []string{"eu"}) {
		t.Fatalf("positive control: open regions %v, want [eu]", got)
	}
	p := PrimaryNode{Region: "eu", Node: "eu-1", PublicIP: "203.0.113.10", NoApps: true}
	if err := s.RegisterPrimary(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := open(); len(got) != 0 {
		t.Errorf("open regions %v with the only server kept free of apps", got)
	}
	if err := s.SetNodeStatus(ctx, admin, "eu-1", "active"); err == nil {
		t.Error("an admin opened the control plane's server to apps")
	}
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('eu-2', 'eu', '203.0.113.13')`)
	if got := open(); !slices.Equal(got, []string{"eu"}) {
		t.Errorf("open regions %v, want [eu] (served by eu-2)", got)
	}
	if err := s.SetNodeStatus(ctx, admin, "eu-2", "draining"); err != nil {
		t.Errorf("other servers can still be drained: %v", err)
	}
	// Turned on again: the server stays draining until an admin opens it.
	p.NoApps = false
	if err := s.RegisterPrimary(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeStatus(ctx, admin, "eu-1", "active"); err != nil {
		t.Errorf("an admin can open it once the setting allows apps: %v", err)
	}
}

// The platform's metrics count the queue, the apps and the outbox, for
// admins only.
func TestPlatformMetricsDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	if _, err := s.PlatformMetrics(ctx, nil); err == nil {
		t.Fatal("metrics without an admin")
	}
	id := newApp(t, s, "shop", "")
	mustExec(t, s, `INSERT INTO deployments(app_id, kind, status, node, created_at) VALUES ($1, 'build', 'queued', 'eu-1', now() - interval '2 minutes')`, id)
	mustExec(t, s, `INSERT INTO deployments(app_id, kind, status, node, started_at, finished_at) VALUES ($1, 'build', 'running', 'eu-1', now() - interval '70 seconds', now() - interval '10 seconds')`, id)
	mustExec(t, s, `INSERT INTO email_outbox(to_addr, subject, body, attempts) VALUES ('a@x', 's', 'b', 1)`)
	m, err := s.PlatformMetrics(ctx, &auth.Admin{ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Jobs) != 1 || m.Jobs[0] != (JobCount{Kind: "build", Status: "queued", N: 1}) {
		t.Errorf("jobs %+v", m.Jobs)
	}
	if m.OldestQueued < 110*time.Second || m.OldestQueued > 10*time.Minute {
		t.Errorf("oldest queued %s, want about 2m", m.OldestQueued)
	}
	if len(m.Finished) != 1 || m.Finished[0].N != 1 || m.Finished[0].AvgSeconds < 59 || m.Finished[0].AvgSeconds > 61 {
		t.Errorf("finished %+v, want one of 60 s", m.Finished)
	}
	if m.Users != 1 || m.Apps["detecting"] != 1 || m.OutboxPending != 1 || m.OutboxFailing != 1 {
		t.Errorf("users %d apps %v outbox %d/%d", m.Users, m.Apps, m.OutboxPending, m.OutboxFailing)
	}
	if len(m.Nodes) != 1 || m.Nodes[0].Name != "eu-1" || !m.Nodes[0].Primary || m.Nodes[0].Apps != 1 {
		t.Errorf("nodes %+v", m.Nodes)
	}
}
