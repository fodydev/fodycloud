// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"testing"
	"time"
)

func TestBandwidthLevel(t *testing.T) {
	cases := []struct {
		used, limit int64
		want        int
	}{{0, 0, 0}, {5000, 0, 0}, {79, 100, 0}, {80, 100, 80}, {99, 100, 80}, {100, 100, 100}, {250, 100, 100}}
	for _, c := range cases {
		if got := bandwidthLevel(c.used, c.limit); got != c.want {
			t.Errorf("bandwidthLevel(%d, %d) = %d, want %d", c.used, c.limit, got, c.want)
		}
	}
}

func TestWarnedLevel(t *testing.T) {
	cases := map[string]int{"": 0, "2026-12:80": 80, "2026-12:100": 100, "2026-11:100": 0, "junk": 0}
	for in, want := range cases {
		if got := warnedLevel(in, "2026-12"); got != want {
			t.Errorf("warnedLevel(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestMonthOf(t *testing.T) {
	// 23:30 on 31 December in Douala (UTC+1) is still December in UTC.
	at := time.Date(2027, 1, 1, 0, 30, 0, 0, time.FixedZone("WAT", 3600))
	start, next := monthOf(at)
	if !start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !next.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("monthOf = %v, %v", start, next)
	}
}
