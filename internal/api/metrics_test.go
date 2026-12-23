// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/service"
)

func TestWriteMetrics(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	m := &service.PlatformStats{
		Jobs:         []service.JobCount{{Kind: "build", Status: "queued", N: 2}, {Kind: "move", Status: "deploying", N: 1}},
		OldestQueued: 90 * time.Second,
		Finished:     []service.JobCount{{Kind: "build", Status: "running", N: 3, AvgSeconds: 61.5}},
		Apps:         map[string]int{"sleeping": 4, "running": 7},
		Users:        12,
		Nodes: []service.NodeMetrics{
			{Name: "cm-1", Region: "cm", Status: "active", LastSeen: now.Add(-20 * time.Second), LastPoll: now.Add(-3 * time.Second), Apps: 5},
			{Name: "eu-1", Region: "eu", Status: "draining", Primary: true, Apps: 6},
			{Name: "et-1", Region: "et\"x\n", Status: "active"},
		},
		OutboxPending: 1, OutboxFailing: 1, OutboxOldest: 30 * time.Second,
		LogErrors: map[string]int64{"worker": 3, "mail": 1},
	}
	var b strings.Builder
	writeMetrics(&b, m, "0.2.0", now)
	out := b.String()
	for _, want := range []string{
		"# HELP fodycloud_jobs Jobs queued or running",
		"# TYPE fodycloud_jobs gauge\n",
		`fodycloud_build_info{version="0.2.0"} 1`,
		`fodycloud_jobs{kind="build",status="queued"} 2`,
		`fodycloud_jobs{kind="move",status="deploying"} 1`,
		"fodycloud_job_oldest_queued_seconds 90\n",
		`fodycloud_job_duration_last_hour_seconds{kind="build",status="running"} 61.5`,
		"fodycloud_apps{status=\"running\"} 7\nfodycloud_apps{status=\"sleeping\"} 4\n",
		`fodycloud_node_info{node="eu-1",region="eu",status="draining",primary="true"} 1`,
		`fodycloud_node_info{node="et-1",region="et\"x ",status="active",primary="false"} 1`,
		`fodycloud_node_heartbeat_age_seconds{node="cm-1"} 20`,
		`fodycloud_node_poll_age_seconds{node="cm-1"} 3`,
		"fodycloud_outbox_oldest_seconds 30\n",
		"# TYPE fodycloud_log_errors_total counter\n",
		"fodycloud_log_errors_total{component=\"mail\"} 1\nfodycloud_log_errors_total{component=\"worker\"} 3\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Count(out, "# TYPE fodycloud_node_info gauge") != 1 {
		t.Error("a family's TYPE is written more than once")
	}
	if strings.Contains(out, `heartbeat_age_seconds{node="eu-1"}`) || strings.Contains(out, `heartbeat_age_seconds{node="et-1"}`) {
		t.Error("an age for the primary or a never-seen agent")
	}
}
