// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/service"
)

// metrics serves the platform's own metrics in Prometheus' text format
// (version 0.0.4), for an admin token: GET /v1/admin/metrics.
func (a *API) metrics(w http.ResponseWriter, r *http.Request, ad *auth.Admin) (any, error) {
	m, err := a.Svc.PlatformMetrics(r.Context(), ad)
	if err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	writeMetrics(w, m, a.About.Version, time.Now())
	return nil, errStreamed
}

// promWriter writes metric families: each one's HELP and TYPE once.
type promWriter struct {
	w    io.Writer
	seen map[string]bool
}

func (p *promWriter) sample(name, help string, value float64, labels ...string) {
	p.write("gauge", name, help, value, labels...)
}

func (p *promWriter) counter(name, help string, value float64, labels ...string) {
	p.write("counter", name, help, value, labels...)
}

func (p *promWriter) write(typ, name, help string, value float64, labels ...string) {
	if !p.seen[name] {
		p.seen[name] = true
		fmt.Fprintf(p.w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	var b strings.Builder
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteByte('{')
		for i := 0; i+1 < len(labels); i += 2 {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%s=%q", labels[i], escapeLabel(labels[i+1]))
		}
		b.WriteByte('}')
	}
	fmt.Fprintf(p.w, "%s %s\n", b.String(), strconv.FormatFloat(value, 'g', -1, 64))
}

// escapeLabel keeps a label value to what %q writes as Prometheus reads it:
// printable text, the backslash and the double quote escaped.
func escapeLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func writeMetrics(w io.Writer, m *service.PlatformStats, version string, now time.Time) {
	p := &promWriter{w: w, seen: map[string]bool{}}
	p.sample("fodycloud_build_info", "The control plane's version.", 1, "version", version)
	for _, j := range m.Jobs {
		p.sample("fodycloud_jobs", "Jobs queued or running (deployments table), by kind and status.", float64(j.N), "kind", j.Kind, "status", j.Status)
	}
	p.sample("fodycloud_job_oldest_queued_seconds", "How long the oldest queued job has waited (0: none queued).", m.OldestQueued.Seconds())
	for _, j := range m.Finished {
		p.sample("fodycloud_jobs_finished_last_hour", "Jobs that ended in the last hour, by kind and status.", float64(j.N), "kind", j.Kind, "status", j.Status)
	}
	for _, j := range m.Finished {
		p.sample("fodycloud_job_duration_last_hour_seconds", "Average duration of the jobs that ended in the last hour.", j.AvgSeconds, "kind", j.Kind, "status", j.Status)
	}
	statuses := make([]string, 0, len(m.Apps))
	for st := range m.Apps {
		statuses = append(statuses, st)
	}
	slices.Sort(statuses)
	for _, st := range statuses {
		p.sample("fodycloud_apps", "Students' apps, by status.", float64(m.Apps[st]), "status", st)
	}
	p.sample("fodycloud_users", "Student accounts.", float64(m.Users))
	for _, n := range m.Nodes {
		p.sample("fodycloud_node_info", "The servers: region, status (active or draining), and whether it's the control plane's.", 1,
			"node", n.Name, "region", n.Region, "status", n.Status, "primary", strconv.FormatBool(n.Primary))
	}
	for _, n := range m.Nodes {
		p.sample("fodycloud_node_apps", "Apps on each server.", float64(n.Apps), "node", n.Name)
	}
	for _, n := range m.Nodes {
		if !n.Primary && !n.LastSeen.IsZero() {
			p.sample("fodycloud_node_heartbeat_age_seconds", "Time since each agent's last heartbeat (agents only; missing: never seen).", now.Sub(n.LastSeen).Seconds(), "node", n.Name)
		}
	}
	for _, n := range m.Nodes {
		if !n.Primary && !n.LastPoll.IsZero() {
			p.sample("fodycloud_node_poll_age_seconds", "Time since each agent's last poll for work, since the control plane started.", now.Sub(n.LastPoll).Seconds(), "node", n.Name)
		}
	}
	p.sample("fodycloud_outbox_pending", "Emails waiting to be sent.", float64(m.OutboxPending))
	p.sample("fodycloud_outbox_failing", "Emails waiting after at least one failed attempt.", float64(m.OutboxFailing))
	p.sample("fodycloud_outbox_oldest_seconds", "How long the oldest unsent email has waited (0: none).", m.OutboxOldest.Seconds())
	for _, c := range m.Certs {
		p.sample("fodycloud_certificates", "The control plane's certificates (the apps' wildcard, custom domains), by kind and state.",
			float64(c.N), "kind", c.Kind, "state", c.State)
	}
	components := make([]string, 0, len(m.LogErrors))
	for c := range m.LogErrors {
		components = append(components, c)
	}
	slices.Sort(components)
	for _, c := range components {
		p.counter("fodycloud_log_errors_total", "Error lines the control plane logged since it started, by component.", float64(m.LogErrors[c]), "component", c)
	}
	if !m.WildcardExpiry.IsZero() {
		p.sample("fodycloud_wildcard_certificate_expiry_seconds", "Time left before the apps' wildcard certificate expires (renewed at two thirds of its life).",
			m.WildcardExpiry.Sub(now).Seconds())
	}
}
