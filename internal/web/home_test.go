// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/plans"
)

// The home page's plan cards come from the plan catalog; its stacks from
// the stack catalog, without the "Other (custom commands)" entries.
func TestHomeData(t *testing.T) {
	c, err := plans.Parse([]byte(`{"plans": {
		"free": {"cpus": 0.25, "memory": "256m", "disk": "1g", "pids": 100, "max_apps": 1, "sleep_after_minutes": 30},
		"student": {"cpus": 1, "memory": "1g", "disk": "5g", "pids": 200, "max_apps": 5, "max_custom_domains": 5, "db_size": "1g", "db_connections": 10}}}`))
	if err != nil {
		t.Fatal(err)
	}
	ps := homePlans(c)
	if len(ps) != 2 || ps[0].Name != "free" || ps[1].Name != "student" {
		t.Fatalf("plans: %+v", ps)
	}
	free, student := strings.Join(ps[0].Features, "|"), strings.Join(ps[1].Features, "|")
	for _, want := range []string{"1 app", "0.25 vCPU", "Sleeps after 30 minutes"} {
		if !strings.Contains(free, want) {
			t.Errorf("free: missing %q in %s", want, free)
		}
	}
	for _, want := range []string{"5 apps", "5 custom domains per app", "PostgreSQL", "Always on"} {
		if !strings.Contains(student, want) {
			t.Errorf("student: missing %q in %s", want, student)
		}
	}
	if strings.Contains(free, "custom domains") {
		t.Error("free: custom domains listed")
	}
	all := ""
	for _, s := range homeStacks() {
		all += s.Language + ": " + strings.Join(s.Frameworks, ", ") + "\n"
	}
	if !strings.Contains(all, "Django") || strings.Contains(all, "Other (custom commands)") {
		t.Errorf("stacks:\n%s", all)
	}
}
