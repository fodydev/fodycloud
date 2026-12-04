// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/health"
	sp "github.com/fodydev/fodycloud/internal/statuspage"
)

var statusNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }
func ago(d time.Duration) *time.Time {
	t := statusNow.Add(-d)
	return &t
}

func healthy() *health.Report {
	return &health.Report{At: statusNow, DiskPercent: 40, MemoryPercent: 50, AppsDB: yes(), BackupOK: ago(3 * time.Hour)}
}

// inputs: eu (primary) and cm (two servers), everything fine.
func inputs() statusInputs {
	return statusInputs{
		Now:     statusNow,
		Regions: []Region{{Name: "eu", Label: "Europe"}, {Name: "cm", Label: "Cameroon"}},
		Nodes: []statusNode{
			{Name: "eu-1", Region: "eu", Primary: true, Reachable: true, Health: healthy()},
			{Name: "cm-1", Region: "cm", Reachable: true, Health: healthy()},
			{Name: "cm-2", Region: "cm", Reachable: true, Health: healthy()},
		},
		Queues:          map[string]regionQueue{},
		MailEnabled:     true,
		incidentRegions: map[int64][]string{},
	}
}

func component(t *testing.T, s sp.Snapshot, region, id string) sp.Component {
	t.Helper()
	comps := s.Platform
	for _, r := range s.Regions {
		if r.Name == region {
			comps = r.Components
		}
	}
	for _, c := range comps {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no component %s in %q", id, region)
	return sp.Component{}
}

func regionOf(s sp.Snapshot, name string) sp.Region {
	for _, r := range s.Regions {
		if r.Name == name {
			return r
		}
	}
	return sp.Region{}
}

func TestStatusRules(t *testing.T) {
	s := computeStatus(inputs())
	if s.Status != sp.Operational || len(s.Regions) != 2 || len(s.Platform) != 2 {
		t.Fatalf("all fine: %s, %d regions, %d platform components", s.Status, len(s.Regions), len(s.Platform))
	}
	for _, id := range []string{"hosting", "builds", "databases", "backups"} {
		if c := component(t, s, "cm", id); c.Status != sp.Operational {
			t.Errorf("cm %s = %s (%s)", id, c.Status, c.Detail)
		}
	}

	cases := []struct {
		name          string
		change        func(*statusInputs)
		region, comp  string
		want          sp.Level
		regionOverall sp.Level
	}{
		{"one of two servers unreachable", func(in *statusInputs) { in.Nodes[1].Reachable = false }, "cm", "hosting", sp.Degraded, sp.Degraded},
		{"every server unreachable", func(in *statusInputs) { in.Nodes[1].Reachable, in.Nodes[2].Reachable = false, false }, "cm", "hosting", sp.Down, sp.Down},
		{"...and builds can't run", func(in *statusInputs) { in.Nodes[1].Reachable, in.Nodes[2].Reachable = false, false }, "cm", "builds", sp.Down, sp.Down},
		{"a full disk", func(in *statusInputs) { in.Nodes[2].Health.DiskPercent = 96 }, "cm", "hosting", sp.Degraded, sp.Degraded},
		{"memory short", func(in *statusInputs) { in.Nodes[2].Health.MemoryPercent = 95 }, "cm", "hosting", sp.Degraded, sp.Degraded},
		{"an app restart-looping is the app's business", func(in *statusInputs) { in.Nodes[2].Health.Restarting = []string{"shop"} }, "cm", "hosting", sp.Operational, sp.Operational},
		{"a build waiting 11 min", func(in *statusInputs) { in.Queues["cm"] = regionQueue{Queued: 3, OldestWait: 11 * time.Minute} }, "cm", "builds", sp.Degraded, sp.Degraded},
		{"a build waiting 9 min", func(in *statusInputs) { in.Queues["cm"] = regionQueue{Queued: 3, OldestWait: 9 * time.Minute} }, "cm", "builds", sp.Operational, sp.Operational},
		{"one database server down", func(in *statusInputs) { in.Nodes[1].Health.AppsDB = no() }, "cm", "databases", sp.Degraded, sp.Degraded},
		{"every database server down", func(in *statusInputs) { in.Nodes[1].Health.AppsDB, in.Nodes[2].Health.AppsDB = no(), no() }, "cm", "databases", sp.Down, sp.Down},
		{"a backup 30 h old", func(in *statusInputs) { in.Nodes[2].Health.BackupOK = ago(30 * time.Hour) }, "cm", "backups", sp.Degraded, sp.Degraded},
		{"a backup 3 days old", func(in *statusInputs) { in.Nodes[2].Health.BackupOK = ago(72 * time.Hour) }, "cm", "backups", sp.Down, sp.Down},
		{"no backup recorded", func(in *statusInputs) {
			for _, n := range in.Nodes {
				n.Health.BackupOK = nil
			}
		}, "cm", "backups", sp.Unknown, sp.Operational},
		{"no fresh reports", func(in *statusInputs) {
			for i := range in.Nodes {
				in.Nodes[i].Health = nil
			}
		}, "cm", "hosting", sp.Operational, sp.Operational},
		{"late emails", func(in *statusInputs) { in.MailOldest = 16 * time.Minute }, "", "email", sp.Degraded, ""},
		{"failing emails", func(in *statusInputs) { in.MailFailing = 1 }, "", "email", sp.Degraded, ""},
		{"maintenance in cm", func(in *statusInputs) {
			in.Nodes[1].Reachable = false
			in.Incidents = []sp.Incident{{ID: 7, Kind: "maintenance", Impact: sp.Maintenance, StartsAt: statusNow.Add(-time.Minute)}}
			in.incidentRegions[7] = []string{"cm"}
		}, "cm", "hosting", sp.Maintenance, sp.Maintenance},
		{"a planned maintenance hasn't started", func(in *statusInputs) {
			in.Nodes[1].Reachable = false
			in.Incidents = []sp.Incident{{ID: 7, Kind: "maintenance", Impact: sp.Maintenance, StartsAt: statusNow.Add(time.Hour)}}
			in.incidentRegions[7] = []string{"cm"}
		}, "cm", "hosting", sp.Degraded, sp.Degraded},
		{"an incident declared in cm", func(in *statusInputs) {
			in.Incidents = []sp.Incident{{ID: 8, Kind: "incident", Impact: sp.Down, StartsAt: statusNow}}
			in.incidentRegions[8] = []string{"cm"}
		}, "cm", "hosting", sp.Operational, sp.Down},
	}
	for _, c := range cases {
		in := inputs()
		c.change(&in)
		s := computeStatus(in)
		if got := component(t, s, c.region, c.comp); got.Status != c.want {
			t.Errorf("%s: %s %s = %s, want %s (%s)", c.name, c.region, c.comp, got.Status, c.want, got.Detail)
		}
		if c.regionOverall != "" {
			if got := regionOf(s, c.region).Status; got != c.regionOverall {
				t.Errorf("%s: region %s = %s, want %s", c.name, c.region, got, c.regionOverall)
			}
			// eu is untouched: the overall status is cm's.
			if got := regionOf(s, "eu").Status; got != sp.Operational {
				t.Errorf("%s: eu = %s", c.name, got)
			}
			if s.Status != sp.Worst(c.regionOverall, sp.Operational) {
				t.Errorf("%s: overall %s, want %s", c.name, s.Status, c.regionOverall)
			}
		}
	}

	// A platform-wide incident: every page shows it, the regions keep their state.
	in := inputs()
	in.Incidents = []sp.Incident{{ID: 9, Kind: "incident", Impact: sp.Degraded, StartsAt: statusNow}}
	if s := computeStatus(in); s.Status != sp.Degraded || regionOf(s, "cm").Status != sp.Operational {
		t.Errorf("platform-wide incident: overall %s, cm %s", s.Status, regionOf(s, "cm").Status)
	}
	// A resolved one counts no more.
	resolved := statusNow
	in.Incidents[0].ResolvedAt = &resolved
	if s := computeStatus(in); s.Status != sp.Operational {
		t.Errorf("resolved incident: overall %s", s.Status)
	}
	// Without email delivery, no Email component; without apps' databases, no Databases.
	in = inputs()
	in.MailEnabled = false
	for _, n := range in.Nodes {
		n.Health.AppsDB = nil
	}
	s = computeStatus(in)
	if len(s.Platform) != 1 || len(regionOf(s, "cm").Components) != 3 {
		t.Errorf("components: platform %v, cm %v", s.Platform, regionOf(s, "cm").Components)
	}
}

func TestDayLevel(t *testing.T) {
	for _, c := range []struct {
		up, deg, down, maint int
		want                 sp.Level
		uptime               float64
	}{
		{0, 0, 0, 0, sp.Unknown, 0},
		{2880, 0, 0, 0, sp.Operational, 100},
		{2870, 0, 0, 10, sp.Maintenance, 100},
		{2879, 1, 0, 0, sp.Degraded, 100},
		{2871, 0, 9, 0, sp.Degraded, 99.68},
		{2870, 0, 10, 0, sp.Down, 99.65},
	} {
		l, up := dayLevel(c.up, c.deg, c.down, c.maint)
		if l != c.want || up != c.uptime {
			t.Errorf("dayLevel(%d,%d,%d,%d) = %s %.2f, want %s %.2f", c.up, c.deg, c.down, c.maint, l, up, c.want, c.uptime)
		}
	}
}
