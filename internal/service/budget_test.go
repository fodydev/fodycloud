// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/plans"
)

func TestFittingSize(t *testing.T) {
	p := plans.Plan{CPUs: 1, Memory: "1g", MemoryTotal: "2g", MaxApps: 5}
	for used, want := range map[int64]string{
		0:          "",     // the most: it follows the plan
		1 << 30:    "",     // exactly the most is left
		1536 << 20: "512m", // the largest step that fits
		1920 << 20: "128m",
	} {
		got, err := fittingSize("student", p, used)
		if err != nil || got != want {
			t.Errorf("used %d: %q, %v; want %q", used, got, err, want)
		}
	}
	_, err := fittingSize("student", p, 1984<<20) // 64 MB left
	if err == nil || !strings.Contains(err.Error(), "your apps use 1.9 GB of the student plan's 2 GB of memory, and this app needs 128 MB") {
		t.Errorf("nothing fits: %v", err)
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{512 << 20: "512 MB", 1 << 30: "1 GB", 1536 << 20: "1.5 GB", 1 << 20: "1 MB"} {
		if got := HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d) = %s", n, got)
		}
	}
}
