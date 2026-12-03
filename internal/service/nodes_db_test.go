// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"maps"
	"testing"
)

// The apps' DNS answers each app with its node's IP: apps of the previous
// release (no node) are on the primary, and nodes with no known IP are left
// to the DNS server's default.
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
	want := map[string]string{"on-eu": "203.0.113.10", "on-eu-named": "203.0.113.10", "on-cm": "203.0.113.12"}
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
