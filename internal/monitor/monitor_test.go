// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package monitor

import (
	"testing"

	"github.com/fodydev/fodycloud/internal/sample"
)

func TestRequestDelta(t *testing.T) {
	if RequestDelta(10, 15) != 5 || RequestDelta(10, 10) != 0 {
		t.Error("normal growth")
	}
	if RequestDelta(100, 3) != 3 { // Traefik restarted: the counter started again
		t.Error("counter reset")
	}
}

func TestEgress(t *testing.T) {
	m := &Monitor{prevTx: map[string]txReading{}, txNodes: map[string]bool{}}
	st := func(tx map[string]int64) map[string]sample.AppStats {
		return map[string]sample.AppStats{"blog": {TxBytes: tx}}
	}
	// First reading of a server: only the baseline.
	if got := m.egress("eu-1", st(map[string]int64{"fc-app-blog-1": 5000})); got["blog"] != 0 {
		t.Fatalf("first reading counted %d", got["blog"])
	}
	// Growth, plus a new container (blue/green swap) counted from zero.
	if got := m.egress("eu-1", st(map[string]int64{"fc-app-blog-1": 7000, "fc-app-blog-2": 300})); got["blog"] != 2300 {
		t.Fatalf("swap: got %d, want 2300", got["blog"])
	}
	// The old container is gone and forgotten; the new one restarted.
	if got := m.egress("eu-1", st(map[string]int64{"fc-app-blog-2": 100})); got["blog"] != 100 {
		t.Fatalf("restart: got %d, want 100", got["blog"])
	}
	if _, ok := m.prevTx["fc-app-blog-1"]; ok {
		t.Error("a removed container is kept")
	}
	// Another server's first reading doesn't forget eu-1's containers.
	m.egress("et-1", st(nil))
	if _, ok := m.prevTx["fc-app-blog-2"]; !ok {
		t.Error("another server's reading forgot eu-1's container")
	}
}
