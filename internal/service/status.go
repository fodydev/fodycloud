// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/appsdns"
	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// The status page (migration 0004). Every 30 s the control plane computes a
// snapshot of the platform from the servers' heartbeats and health reports,
// the build queue, the email outbox and the admins' incidents: per region
// (app hosting, builds, databases, backups) and platform-wide (dashboard
// and API, email). Visitors get the stored snapshot, never a query; the
// agents keep a copy for when the control plane is down.

// Thresholds of the status rules.
const (
	statusHistoryDays      = 90
	healthFreshFor         = 5 * time.Minute  // older reports don't count
	fullPercent            = 95.0             // disk or memory: hosting is degraded
	buildWaitDegraded      = 10 * time.Minute // the oldest queued build
	backupOKFor            = 26 * time.Hour
	backupDegradedFor      = 50 * time.Hour
	emailLateAfter         = 15 * time.Minute
	emailFailAttempts      = 3
	pastIncidentsDays      = 14
	maintenanceNoticeAhead = 24 * time.Hour // students see a maintenance this long before it starts
	// downAfter: a day with this much downtime (counted in snapshots)
	// shows as down in the history.
	downAfter = 5 * time.Minute
)

// RecordHealth stores a server's health report.
func (s *Service) RecordHealth(ctx context.Context, node string, r health.Report) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(ctx, `UPDATE nodes SET health=$2, health_at=now() WHERE name=$1`, node, b)
	return err
}

// Status is the last computed snapshot (nil before the first one).
func (s *Service) Status() *statuspage.Snapshot { return s.status.Load() }

// RunStatus computes the snapshot every statuspage.Every until ctx is
// cancelled.
func (s *Service) RunStatus(ctx context.Context) {
	periodic.Every(ctx, statuspage.Every, periodic.Logged(s.Log, "status page", func(ctx context.Context) error {
		_, err := s.ComputeStatus(ctx)
		return err
	}))
}

// statusNode is what the rules know of a server.
type statusNode struct {
	Name, Region string
	Primary      bool
	Reachable    bool
	Health       *health.Report // nil: no fresh report
}

// regionQueue is a region's build queue.
type regionQueue struct {
	Queued     int
	OldestWait time.Duration // of the oldest queued job
	AvgWait    time.Duration // of the jobs started in the last hour
	Started    int
}

// statusInputs is everything the rules look at.
type statusInputs struct {
	Now         time.Time
	Regions     []Region // with at least one node
	Nodes       []statusNode
	Queues      map[string]regionQueue
	MailEnabled bool
	MailOldest  time.Duration // of the oldest pending email (0: none)
	MailFailing int           // pending emails that failed emailFailAttempts times
	Incidents   []statuspage.Incident
	// incidentRegions: region names of each incident (Incidents carry labels).
	incidentRegions map[int64][]string
}

// computeStatus applies the rules: a pure function of its inputs.
func computeStatus(in statusInputs) statuspage.Snapshot {
	snap := statuspage.Snapshot{GeneratedAt: in.Now.UTC(), Incidents: in.Incidents}
	var overall []statuspage.Level
	for _, g := range in.Regions {
		r := in.regionStatus(g)
		snap.Regions = append(snap.Regions, r)
		overall = append(overall, r.Status)
	}
	snap.Platform = in.platformStatus()
	for _, c := range snap.Platform {
		overall = append(overall, c.Status)
	}
	for _, inc := range in.openIncidents() {
		if len(in.incidentRegions[inc.ID]) == 0 { // platform-wide
			overall = append(overall, inc.Impact)
		}
	}
	snap.Status = statuspage.Worst(overall...)
	return snap
}

// regionStatus is a region's components; a maintenance turns their
// problems into Maintenance, and an incident an admin declared counts even
// when the checks pass.
func (in statusInputs) regionStatus(g Region) statuspage.Region {
	var nodes []statusNode
	for _, n := range in.Nodes {
		if n.Region == g.Name {
			nodes = append(nodes, n)
		}
	}
	comps := []statuspage.Component{hostingStatus(nodes), buildsStatus(nodes, in.Queues[g.Name])}
	if c, ok := databasesStatus(nodes); ok {
		comps = append(comps, c)
	}
	comps = append(comps, backupsStatus(nodes, in.Now))
	maint := in.inMaintenance(g.Name)
	var levels []statuspage.Level
	for i := range comps {
		if maint && (comps[i].Status == statuspage.Degraded || comps[i].Status == statuspage.Down) {
			comps[i].Status = statuspage.Maintenance
		}
		levels = append(levels, comps[i].Status)
	}
	for _, inc := range in.openIncidents() {
		if len(in.incidentRegions[inc.ID]) > 0 && in.affects(inc, g.Name) {
			levels = append(levels, inc.Impact)
		}
	}
	return statuspage.Region{Name: g.Name, Label: g.Label, Status: statuspage.Worst(levels...), Components: comps}
}

// platformStatus is the platform-wide components: the dashboard and API
// (up, since it computes this), and email when it's delivered.
func (in statusInputs) platformStatus() []statuspage.Component {
	comps := []statuspage.Component{{ID: "web", Name: "Dashboard & API", Status: statuspage.Operational}}
	if in.MailEnabled {
		c := statuspage.Component{ID: "email", Name: "Email", Status: statuspage.Operational}
		if in.MailOldest > emailLateAfter || in.MailFailing > 0 {
			c.Status, c.Detail = statuspage.Degraded, "Emails are delayed."
		}
		comps = append(comps, c)
	}
	if in.inMaintenance("") {
		for i, c := range comps {
			if c.Status != statuspage.Operational {
				comps[i].Status = statuspage.Maintenance
			}
		}
	}
	return comps
}

// openIncidents are the unresolved incidents (not maintenances).
func (in statusInputs) openIncidents() []statuspage.Incident {
	var out []statuspage.Incident
	for _, inc := range in.Incidents {
		if inc.Kind == "incident" && !inc.Resolved() {
			out = append(out, inc)
		}
	}
	return out
}

// affects reports whether an incident concerns a region ("": the
// platform's components): platform-wide ones concern every region.
func (in statusInputs) affects(inc statuspage.Incident, region string) bool {
	names := in.incidentRegions[inc.ID]
	return len(names) == 0 || slices.Contains(names, region)
}

// inMaintenance reports whether a maintenance is under way in a region
// ("": platform-wide).
func (in statusInputs) inMaintenance(region string) bool {
	for _, inc := range in.Incidents {
		if inc.Kind == "maintenance" && !inc.Resolved() && !inc.StartsAt.After(in.Now) && in.affects(inc, region) {
			return true
		}
	}
	return false
}

func hostingStatus(nodes []statusNode) statuspage.Component {
	c := statuspage.Component{ID: "hosting", Name: "App hosting", Status: statuspage.Operational}
	up := 0
	full := false
	for _, n := range nodes {
		if !n.Reachable {
			continue
		}
		up++
		if h := n.Health; h != nil && (h.DiskPercent >= fullPercent || h.MemoryPercent >= fullPercent) {
			full = true
		}
	}
	switch {
	case up == 0:
		c.Status, c.Detail = statuspage.Down, "The region's servers can't be reached."
	case up < len(nodes):
		c.Status, c.Detail = statuspage.Degraded, fmt.Sprintf("%d of %d servers can't be reached: some apps are offline.", len(nodes)-up, len(nodes))
	case full:
		c.Status, c.Detail = statuspage.Degraded, "A server is short of disk space or memory: apps may be slow."
	}
	return c
}

func buildsStatus(nodes []statusNode, q regionQueue) statuspage.Component {
	c := statuspage.Component{ID: "builds", Name: "Builds", Status: statuspage.Operational}
	reachable := slices.ContainsFunc(nodes, func(n statusNode) bool { return n.Reachable })
	switch {
	case q.Queued == 0:
		c.Detail = "No builds waiting."
	case q.Queued == 1:
		c.Detail = "1 build waiting."
	default:
		c.Detail = fmt.Sprintf("%d builds waiting.", q.Queued)
	}
	if q.Started > 0 {
		c.Detail += " Average wait over the last hour: " + roughDuration(q.AvgWait) + "."
	}
	switch {
	case !reachable:
		c.Status, c.Detail = statuspage.Down, "No server of the region can build right now."
	case q.Queued > 0 && q.OldestWait > buildWaitDegraded:
		c.Status = statuspage.Degraded
	}
	return c
}

// databasesStatus: only where the apps' PostgreSQL is offered.
func databasesStatus(nodes []statusNode) (statuspage.Component, bool) {
	c := statuspage.Component{ID: "databases", Name: "Databases", Status: statuspage.Unknown}
	offered, ok, bad := false, 0, 0
	for _, n := range nodes {
		if n.Health == nil || n.Health.AppsDB == nil {
			continue
		}
		offered = true
		switch {
		case !n.Reachable:
			bad++
		case *n.Health.AppsDB:
			ok++
		default:
			bad++
		}
	}
	if !offered {
		return c, false
	}
	switch {
	case bad == 0:
		c.Status = statuspage.Operational
	case ok == 0:
		c.Status, c.Detail = statuspage.Down, "Apps can't reach their databases."
	default:
		c.Status, c.Detail = statuspage.Degraded, "Some apps can't reach their databases."
	}
	return c, true
}

func backupsStatus(nodes []statusNode, now time.Time) statuspage.Component {
	c := statuspage.Component{ID: "backups", Name: "Backups", Status: statuspage.Unknown}
	var levels []statuspage.Level
	var oldest *time.Time
	for _, n := range nodes {
		if n.Health == nil || n.Health.BackupOK == nil {
			continue
		}
		t := *n.Health.BackupOK
		if oldest == nil || t.Before(*oldest) {
			oldest = &t
		}
		switch age := now.Sub(t); {
		case age < backupOKFor:
			levels = append(levels, statuspage.Operational)
		case age < backupDegradedFor:
			levels = append(levels, statuspage.Degraded)
		default:
			levels = append(levels, statuspage.Down)
		}
	}
	if oldest == nil {
		c.Detail = "No backup recorded yet."
		return c
	}
	c.Status = statuspage.Worst(levels...)
	c.Detail = "Last backup " + roughDuration(now.Sub(*oldest)) + " ago."
	return c
}

// roughDuration: "40 s", "12 min", "5 h", "3 days".
func roughDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// dayLevel is a day's state from its counts: a few minutes down make it a
// down day, any degraded or down snapshot a degraded one.
func dayLevel(up, degraded, down, maint int) (statuspage.Level, float64) {
	total := up + degraded + down + maint
	if total == 0 {
		return statuspage.Unknown, 0
	}
	uptime := float64(int(10000*float64(total-down)/float64(total))) / 100
	switch {
	case down >= int(downAfter/statuspage.Every):
		return statuspage.Down, uptime
	case down+degraded > 0:
		return statuspage.Degraded, uptime
	case maint > 0:
		return statuspage.Maintenance, uptime
	}
	return statuspage.Operational, uptime
}

// ComputeStatus computes the snapshot, counts it in today's history and
// keeps it: RunStatus's every 30 s, the history's unit.
func (s *Service) ComputeStatus(ctx context.Context) (*statuspage.Snapshot, error) {
	return s.updateStatus(ctx, true)
}

// updateStatus computes and keeps the snapshot, counted in the history
// only when record is set: an admin's change recomputes it at once
// (refreshStatus) without counting one more snapshot for today.
func (s *Service) updateStatus(ctx context.Context, record bool) (*statuspage.Snapshot, error) {
	in, err := s.statusInputs(ctx)
	if err != nil {
		return nil, err
	}
	snap := computeStatus(in)
	if record {
		if err := s.recordStatusDay(ctx, &snap); err != nil {
			return nil, err
		}
	}
	if err := s.statusHistory(ctx, &snap); err != nil {
		return nil, err
	}
	snap.Copies = s.statusCopies(in)
	s.status.Store(&snap)
	return &snap, nil
}

func (s *Service) statusInputs(ctx context.Context) (statusInputs, error) {
	in := statusInputs{Now: s.now(), MailEnabled: s.MailEnabled}
	var err error
	if in.Nodes, err = s.statusNodes(ctx, in.Now); err != nil {
		return in, err
	}
	if in.Regions, err = s.statusRegions(ctx, in.Nodes); err != nil {
		return in, err
	}
	if in.Queues, err = s.regionQueues(ctx, in.Now); err != nil {
		return in, err
	}
	if in.MailEnabled {
		if in.MailOldest, in.MailFailing, err = s.outboxDelay(ctx, in.Now); err != nil {
			return in, err
		}
	}
	in.Incidents, in.incidentRegions, err = s.loadIncidents(ctx, `WHERE i.resolved_at IS NULL OR i.resolved_at > $1`,
		in.Now.Add(-pastIncidentsDays*24*time.Hour))
	return in, err
}

// statusNodes is what the rules know of each server. An unreachable
// server's last report counts, however old: it still tells its last backup.
func (s *Service) statusNodes(ctx context.Context, now time.Time) ([]statusNode, error) {
	rows, err := s.DB.Query(ctx, `SELECT name, region, is_primary, last_seen, health, health_at FROM nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []statusNode
	var n statusNode
	var seen, healthAt *time.Time
	var raw []byte
	_, err = pgx.ForEachRow(rows, []any{&n.Name, &n.Region, &n.Primary, &seen, &raw, &healthAt}, func() error {
		n.Reachable = reachable(n.Primary, seen, now)
		n.Health = nil
		if h := parseHealth(raw, healthAt); h != nil && (now.Sub(*healthAt) < healthFreshFor || !n.Reachable) {
			n.Health = h
		}
		out = append(out, n)
		return nil
	})
	return out, err
}

// parseHealth decodes a stored health report: nil when there is none.
func parseHealth(raw []byte, at *time.Time) *health.Report {
	var h health.Report
	if at == nil || json.Unmarshal(raw, &h) != nil || h.At.IsZero() {
		return nil
	}
	return &h
}

// statusRegions is the regions with servers: the control plane's first,
// then by label.
func (s *Service) statusRegions(ctx context.Context, nodes []statusNode) ([]Region, error) {
	all, err := s.Regions(ctx)
	if err != nil {
		return nil, err
	}
	var out []Region
	for _, g := range all {
		if slices.ContainsFunc(nodes, func(n statusNode) bool { return n.Region == g.Name }) {
			out = append(out, g)
		}
	}
	slices.SortStableFunc(out, func(a, b Region) int { return strings.Compare(a.Label, b.Label) })
	s.primaryFirst(out)
	return out, nil
}

// regionQueues is the build queue of each region: a job counts in the
// region of the server it runs on.
func (s *Service) regionQueues(ctx context.Context, now time.Time) (map[string]regionQueue, error) {
	rows, err := s.DB.Query(ctx, `SELECT n.region,
			count(*) FILTER (WHERE d.status='queued'),
			COALESCE(EXTRACT(EPOCH FROM $1 - min(d.created_at) FILTER (WHERE d.status='queued')), 0),
			count(*) FILTER (WHERE d.started_at > $1 - interval '1 hour'),
			COALESCE(EXTRACT(EPOCH FROM avg(d.started_at - d.created_at) FILTER (WHERE d.started_at > $1 - interval '1 hour')), 0)
		FROM deployments d JOIN apps a ON a.id = d.app_id
		JOIN nodes n ON n.name = `+nodeOf("d.node", "a.node")+`
		WHERE d.status='queued' OR d.started_at > $1 - interval '1 hour'
		GROUP BY n.region`, now)
	if err != nil {
		return nil, err
	}
	queues := map[string]regionQueue{}
	var region string
	var q regionQueue
	var oldest, avg float64
	_, err = pgx.ForEachRow(rows, []any{&region, &q.Queued, &oldest, &q.Started, &avg}, func() error {
		q.OldestWait, q.AvgWait = seconds(oldest), seconds(avg)
		queues[region] = q
		return nil
	})
	return queues, err
}

// outboxDelay is the age of the oldest email waiting, and how many failed
// emailFailAttempts times.
func (s *Service) outboxDelay(ctx context.Context, now time.Time) (time.Duration, int, error) {
	var oldest float64
	var failing int
	err := s.DB.QueryRow(ctx, `SELECT COALESCE(EXTRACT(EPOCH FROM $1 - min(created_at)), 0),
			count(*) FILTER (WHERE attempts >= $2)
		FROM email_outbox WHERE sent_at IS NULL`, now, emailFailAttempts).Scan(&oldest, &failing)
	return seconds(oldest), failing, err
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// recordStatusDay counts this snapshot in today's history and forgets
// days older than the history.
func (s *Service) recordStatusDay(ctx context.Context, snap *statuspage.Snapshot) error {
	day := snap.GeneratedAt.UTC().Format(time.DateOnly)
	batch := &pgx.Batch{}
	add := func(region string, c statuspage.Component) {
		col := map[statuspage.Level]string{statuspage.Operational: "up", statuspage.Degraded: "degraded",
			statuspage.Down: "down", statuspage.Maintenance: "maintenance"}[c.Status]
		if col == "" {
			return // no data: not counted
		}
		batch.Queue(`INSERT INTO status_daily(day, region, component, `+col+`) VALUES ($1,$2,$3,1)
			ON CONFLICT (day, region, component) DO UPDATE SET `+col+` = status_daily.`+col+` + 1`, day, region, c.ID)
	}
	for _, r := range snap.Regions {
		for _, c := range r.Components {
			add(r.Name, c)
		}
	}
	for _, c := range snap.Platform {
		add("", c)
	}
	batch.Queue(`DELETE FROM status_daily WHERE day < $1::date - $2::int`, day, statusHistoryDays-1) // today and the 89 days before
	return s.DB.SendBatch(ctx, batch).Close()
}

// statusHistory fills each component's last 90 days.
func (s *Service) statusHistory(ctx context.Context, snap *statuspage.Snapshot) error {
	today := snap.GeneratedAt.UTC().Truncate(24 * time.Hour)
	first := today.AddDate(0, 0, -(statusHistoryDays - 1))
	rows, err := s.DB.Query(ctx, `SELECT day, region, component, up, degraded, down, maintenance
		FROM status_daily WHERE day >= $1`, first)
	if err != nil {
		return err
	}
	type key struct{ day, region, comp string }
	counts := map[key][4]int{}
	for rows.Next() {
		var day time.Time
		var region, comp string
		var c [4]int
		if err := rows.Scan(&day, &region, &comp, &c[0], &c[1], &c[2], &c[3]); err != nil {
			rows.Close()
			return err
		}
		counts[key{day.Format(time.DateOnly), region, comp}] = c
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	fill := func(region string, c *statuspage.Component) {
		c.History = make([]statuspage.Day, 0, statusHistoryDays)
		for d := first; !d.After(today); d = d.AddDate(0, 0, 1) {
			date := d.Format(time.DateOnly)
			n := counts[key{date, region, c.ID}]
			l, up := dayLevel(n[0], n[1], n[2], n[3])
			c.History = append(c.History, statuspage.Day{Date: date, Status: l, Uptime: up})
		}
	}
	for i := range snap.Regions {
		for j := range snap.Regions[i].Components {
			fill(snap.Regions[i].Name, &snap.Regions[i].Components[j])
		}
	}
	for j := range snap.Platform {
		fill("", &snap.Platform[j])
	}
	return nil
}

// StatusCopyHost is the host a server serves its copy of the status page
// on: two labels under the apps' domain, like its latency probe.
func (s *Service) StatusCopyHost(node string) string {
	if s.Deployer == nil || s.Deployer.AppsDomain == "" {
		return ""
	}
	return appsdns.StatusHost(node, s.Deployer.AppsDomain)
}

// statusCopies lists the other servers' copies (with the status page and
// the apps' DNS on).
func (s *Service) statusCopies(in statusInputs) []statuspage.Copy {
	if !s.StatusPage || !s.AppsDNS {
		return nil
	}
	var out []statuspage.Copy
	for _, g := range in.Regions {
		for _, n := range in.Nodes {
			if n.Region == g.Name && !n.Primary {
				out = append(out, statuspage.Copy{Region: g.Label, URL: "https://" + s.StatusCopyHost(n.Name) + "/"})
			}
		}
	}
	return out
}

// loadIncidents reads incidents (where: a condition on i, with $1) and
// their updates, newest first.
func (s *Service) loadIncidents(ctx context.Context, where string, arg any) ([]statuspage.Incident, map[int64][]string, error) {
	rows, err := s.DB.Query(ctx, `SELECT i.id, i.kind, i.title, i.impact, i.regions,
			COALESCE((SELECT array_agg(g.label ORDER BY g.label) FROM regions g WHERE g.name = ANY(i.regions)), '{}'),
			i.starts_at, i.ends_at, i.resolved_at
		FROM incidents i `+where+` ORDER BY i.resolved_at IS NULL DESC, i.starts_at DESC, i.id DESC`, arg)
	if err != nil {
		return nil, nil, err
	}
	names := map[int64][]string{}
	var list []statuspage.Incident
	byID := map[int64]int{}
	for rows.Next() {
		var inc statuspage.Incident
		var regions []string
		var impact string
		if err := rows.Scan(&inc.ID, &inc.Kind, &inc.Title, &impact, &regions, &inc.Regions, &inc.StartsAt, &inc.EndsAt, &inc.ResolvedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		inc.Impact = statuspage.Level(impact)
		inc.Updates = []statuspage.Update{}
		names[inc.ID] = regions
		byID[inc.ID] = len(list)
		list = append(list, inc)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(list) == 0 {
		return list, names, err
	}
	ids := make([]int64, 0, len(list))
	for _, inc := range list {
		ids = append(ids, inc.ID)
	}
	rows, err = s.DB.Query(ctx, `SELECT incident_id, status, body, created_at FROM incident_updates
		WHERE incident_id = ANY($1) ORDER BY created_at DESC, id DESC`, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var u statuspage.Update
		if err := rows.Scan(&id, &u.Status, &u.Body, &u.At); err != nil {
			return nil, nil, err
		}
		inc := &list[byID[id]]
		if len(inc.Updates) == 0 {
			inc.Status = u.Status
		}
		inc.Updates = append(inc.Updates, u)
	}
	return list, names, rows.Err()
}

// NewIncident is an incident or maintenance an admin posts.
type NewIncident struct {
	Kind     string     `json:"kind"`   // incident | maintenance
	Title    string     `json:"title"`  //
	Impact   string     `json:"impact"` // degraded | down (incidents)
	Regions  []string   `json:"regions"`
	Status   string     `json:"status"` // the first update's
	Body     string     `json:"body"`
	StartsAt *time.Time `json:"starts_at"` // maintenance
	EndsAt   *time.Time `json:"ends_at"`   // maintenance
}

var updateStatuses = map[string][]string{
	"incident":    {"investigating", "identified", "monitoring", "resolved"},
	"maintenance": {"scheduled", "in_progress", "completed"},
}

func closes(status string) bool { return status == "resolved" || status == "completed" }

func checkUpdate(kind, status, body string) error {
	if !slices.Contains(updateStatuses[kind], status) {
		return invalid("the status of %s must be one of: %s", map[string]string{"incident": "an incident", "maintenance": "a maintenance"}[kind],
			strings.Join(updateStatuses[kind], ", "))
	}
	if strings.TrimSpace(body) == "" || len(body) > 2000 {
		return invalid("the message must have 1 to 2000 characters")
	}
	return nil
}

// CreateIncident posts an incident or a maintenance window.
func (s *Service) CreateIncident(ctx context.Context, a *auth.Admin, n NewIncident) (int64, error) {
	if err := requireAdmin(a); err != nil {
		return 0, err
	}
	n.Title = strings.TrimSpace(n.Title)
	if n.Kind != "incident" && n.Kind != "maintenance" {
		return 0, invalid("kind must be incident or maintenance")
	}
	if n.Title == "" || len(n.Title) > 120 {
		return 0, invalid("the title must have 1 to 120 characters")
	}
	if n.Status == "" {
		n.Status = updateStatuses[n.Kind][0]
	}
	if err := checkUpdate(n.Kind, n.Status, n.Body); err != nil {
		return 0, err
	}
	starts := s.now()
	if n.Kind == "maintenance" {
		n.Impact = "maintenance"
		if n.StartsAt == nil || n.EndsAt == nil || !n.EndsAt.After(*n.StartsAt) {
			return 0, invalid("a maintenance needs a start and a later end")
		}
		starts = *n.StartsAt
	} else if n.Impact != "degraded" && n.Impact != "down" {
		return 0, invalid("the impact of an incident must be degraded or down")
	}
	regions := []string{}
	for _, r := range n.Regions {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(regions, r) {
			regions = append(regions, r)
		}
	}
	slices.Sort(regions)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if len(regions) > 0 {
		var known int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM regions WHERE name = ANY($1)`, regions).Scan(&known); err != nil {
			return 0, err
		}
		if known != len(regions) {
			return 0, invalid("unknown region in %s", strings.Join(regions, ", "))
		}
	}
	var resolved *time.Time
	if closes(n.Status) {
		now := s.now()
		resolved = &now
	}
	by := adminRef(a)
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO incidents(kind, title, impact, regions, starts_at, ends_at, resolved_at, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`,
		n.Kind, n.Title, n.Impact, regions, starts, n.EndsAt, resolved, by).Scan(&id); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO incident_updates(incident_id, status, body, created_by) VALUES ($1,$2,$3,$4)`,
		id, n.Status, strings.TrimSpace(n.Body), by); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	s.refreshStatus(ctx)
	return id, nil
}

// AddIncidentUpdate posts an update; "resolved" or "completed" closes it.
func (s *Service) AddIncidentUpdate(ctx context.Context, a *auth.Admin, id int64, status, body string) error {
	if err := requireAdmin(a); err != nil {
		return err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var kind string
	var resolved *time.Time
	err = tx.QueryRow(ctx, `SELECT kind, resolved_at FROM incidents WHERE id=$1 FOR UPDATE`, id).Scan(&kind, &resolved)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: incident %d", ErrNotFound, id)
	}
	if err != nil {
		return err
	}
	if resolved != nil {
		return invalid("this %s is already over", kind)
	}
	if err := checkUpdate(kind, status, body); err != nil {
		return err
	}
	by := adminRef(a)
	if _, err := tx.Exec(ctx, `INSERT INTO incident_updates(incident_id, status, body, created_by) VALUES ($1,$2,$3,$4)`,
		id, status, strings.TrimSpace(body), by); err != nil {
		return err
	}
	if closes(status) {
		if _, err := tx.Exec(ctx, `UPDATE incidents SET resolved_at=$2 WHERE id=$1`, id, s.now()); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.refreshStatus(ctx)
	return nil
}

// refreshStatus recomputes the snapshot after an admin's change, so the
// page shows it at once.
func (s *Service) refreshStatus(ctx context.Context) {
	if _, err := s.updateStatus(ctx, false); err != nil && s.Log != nil {
		s.Log.Error("status page", "err", err)
	}
}

// adminRef is the admin to record as author (nil for the CLI's ID 0).
func adminRef(a *auth.Admin) *int64 {
	if a == nil || a.ID == 0 {
		return nil
	}
	return &a.ID
}

// Incidents lists the open incidents and maintenance windows, and those
// closed in the last 30 days (admins).
func (s *Service) Incidents(ctx context.Context, a *auth.Admin) ([]statuspage.Incident, error) {
	if err := requireAdmin(a); err != nil {
		return nil, err
	}
	list, _, err := s.loadIncidents(ctx, `WHERE i.resolved_at IS NULL OR i.resolved_at > $1`, s.now().Add(-30*24*time.Hour))
	return list, err
}

// ActiveNotices are the incidents and maintenance windows a student is
// shown in the dashboard: platform-wide ones, and those of the regions
// their apps are in. Maintenance shows from a day before it starts.
func (s *Service) ActiveNotices(ctx context.Context, u *auth.User) ([]statuspage.Incident, error) {
	if u == nil {
		return nil, nil
	}
	var regions []string
	rows, err := s.DB.Query(ctx, `SELECT DISTINCT n.region FROM apps a
		JOIN nodes n ON n.name = `+nodeOf("a.node")+`
		WHERE a.user_id=$1`, u.ID)
	if err != nil {
		return nil, err
	}
	if regions, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, err
	}
	list, names, err := s.loadIncidents(ctx, `WHERE i.resolved_at IS NULL AND i.starts_at <= $1`, s.now().Add(maintenanceNoticeAhead))
	if err != nil {
		return nil, err
	}
	var out []statuspage.Incident
	for _, inc := range list {
		r := names[inc.ID]
		if len(r) == 0 || slices.ContainsFunc(r, func(name string) bool { return slices.Contains(regions, name) }) {
			out = append(out, inc)
		}
	}
	return out, nil
}

// Diagnostics is the admins' detailed view of the platform.
type Diagnostics struct {
	Snapshot *statuspage.Snapshot `json:"snapshot"`
	Servers  []ServerHealth       `json:"servers"`
	Outbox   OutboxState          `json:"outbox"`
	Stuck    []StuckJob           `json:"stuck_jobs"`
}

// ServerHealth is a server and its last health report.
type ServerHealth struct {
	Node
	Health   *health.Report `json:"health,omitempty"`
	HealthAt *time.Time     `json:"health_at,omitempty"`
	// Problems are the thresholds it is past, in words.
	Problems []string `json:"problems"`
}

// OutboxState is the email outbox's backlog.
type OutboxState struct {
	Enabled bool       `json:"enabled"`
	Pending int        `json:"pending"`
	Failing int        `json:"failing"` // failed emailFailAttempts times or more
	Oldest  *time.Time `json:"oldest,omitempty"`
}

// StuckJob is a job queued or running for too long.
type StuckJob struct {
	ID     int64     `json:"id"`
	App    string    `json:"app"`
	Node   string    `json:"node"`
	Kind   string    `json:"kind"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
}

// Admin thresholds (stricter than the public page's, to act before it).
const (
	diagDiskPercent   = 90.0
	diagMemoryPercent = 90.0
	diagCertDays      = 7
	stuckQueued       = 10 * time.Minute
	// A job is stuck once it runs past its own deadline (the worker's) by
	// stuckMargin: a build gets BuildTimeout and DeployTime to deploy, a
	// move BuildTimeout and MoveTimeout (its copy, DNS wait and deploy).
	stuckMargin         = 5 * time.Minute
	defaultBuildTimeout = 15 * time.Minute // config's default, for a Service without one
)

// DeployTime is what a build job gets on top of its build to deploy: its
// deadline is BuildTimeout + DeployTime (the worker's).
const DeployTime = 5 * time.Minute

// runLimits are how long a build and a move may run before they're stuck.
func (s *Service) runLimits() (build, move time.Duration) {
	bt := cmp.Or(s.BuildTimeout, defaultBuildTimeout)
	return bt + DeployTime + stuckMargin, bt + cmp.Or(s.MoveTimeout, DefaultMoveTimeout) + stuckMargin
}

// AdminStatus is the diagnostics (admins only).
func (s *Service) AdminStatus(ctx context.Context, a *auth.Admin) (*Diagnostics, error) {
	if err := requireAdmin(a); err != nil {
		return nil, err
	}
	nodes, err := s.Nodes(ctx, a)
	if err != nil {
		return nil, err
	}
	reports, err := s.healthReports(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	d := &Diagnostics{Snapshot: s.Status(), Servers: []ServerHealth{}}
	for _, n := range nodes {
		sh := reports[n.Name]
		sh.Node = n
		sh.Problems = serverProblems(sh, now)
		d.Servers = append(d.Servers, sh)
	}
	if d.Outbox, err = s.outboxState(ctx); err != nil {
		return nil, err
	}
	if d.Stuck, err = s.stuckJobs(ctx, now); err != nil {
		return nil, err
	}
	return d, nil
}

// healthReports is each server's last health report.
func (s *Service) healthReports(ctx context.Context) (map[string]ServerHealth, error) {
	rows, err := s.DB.Query(ctx, `SELECT name, health, health_at FROM nodes`)
	if err != nil {
		return nil, err
	}
	out := map[string]ServerHealth{}
	var name string
	var raw []byte
	var at *time.Time
	_, err = pgx.ForEachRow(rows, []any{&name, &raw, &at}, func() error {
		sh := ServerHealth{Health: parseHealth(raw, at)}
		if at != nil {
			t := *at // its own copy: the scan may reuse at
			sh.HealthAt = &t
		}
		out[name] = sh
		return nil
	})
	return out, err
}

func (s *Service) outboxState(ctx context.Context) (OutboxState, error) {
	o := OutboxState{Enabled: s.MailEnabled}
	err := s.DB.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE attempts >= $1), min(created_at)
		FROM email_outbox WHERE sent_at IS NULL`, emailFailAttempts).Scan(&o.Pending, &o.Failing, &o.Oldest)
	return o, err
}

// stuckJobs are the jobs queued for over stuckQueued, and those running
// past their limit (runLimits).
func (s *Service) stuckJobs(ctx context.Context, now time.Time) ([]StuckJob, error) {
	buildLimit, moveLimit := s.runLimits()
	rows, err := s.DB.Query(ctx, `SELECT d.id, a.name, `+nodeOf("d.node", "a.node")+`, d.kind, d.status,
			COALESCE(d.started_at, d.created_at)
		FROM deployments d JOIN apps a ON a.id = d.app_id
		WHERE (d.status='queued' AND d.created_at < $1)
			OR (d.status IN ('building', 'deploying') AND d.started_at < CASE WHEN d.kind='move' THEN $3::timestamptz ELSE $2::timestamptz END)
		ORDER BY d.id`, now.Add(-stuckQueued), now.Add(-buildLimit), now.Add(-moveLimit))
	if err != nil {
		return nil, err
	}
	stuck := []StuckJob{}
	var j StuckJob
	_, err = pgx.ForEachRow(rows, []any{&j.ID, &j.App, &j.Node, &j.Kind, &j.Status, &j.Since}, func() error {
		stuck = append(stuck, j)
		return nil
	})
	return stuck, err
}

func serverProblems(sh ServerHealth, now time.Time) []string {
	p := []string{}
	if !sh.Reachable {
		p = append(p, "unreachable: no heartbeat for "+roughDuration(sinceOr(sh.LastSeen, now))+" or more")
	}
	h := sh.Health
	switch {
	case h == nil:
		return append(p, "no health report yet")
	case sh.HealthAt != nil && now.Sub(*sh.HealthAt) > healthFreshFor:
		p = append(p, "last health report "+roughDuration(now.Sub(*sh.HealthAt))+" old")
	}
	if h.DiskPercent >= diagDiskPercent {
		p = append(p, fmt.Sprintf("disk %.0f%% full", h.DiskPercent))
	}
	if h.MemoryPercent >= diagMemoryPercent {
		p = append(p, fmt.Sprintf("memory %.0f%% used", h.MemoryPercent))
	}
	if h.AppsDB != nil && !*h.AppsDB {
		p = append(p, "the apps' PostgreSQL doesn't answer")
	}
	if h.DNS != nil && !*h.DNS {
		p = append(p, "the apps' DNS doesn't answer")
	}
	if len(h.Restarting) > 0 {
		p = append(p, "apps restarting in a loop: "+strings.Join(h.Restarting, ", "))
	}
	if h.CertExpiry != nil && h.CertExpiry.Sub(now) < diagCertDays*24*time.Hour {
		p = append(p, "a certificate expires "+h.CertExpiry.Format("2006-01-02 15:04 UTC"))
	}
	switch {
	case h.BackupOK == nil:
		p = append(p, "no backup recorded")
	case now.Sub(*h.BackupOK) > backupOKFor:
		p = append(p, "last backup "+roughDuration(now.Sub(*h.BackupOK))+" ago")
	}
	for _, e := range h.Errors {
		p = append(p, "check failed: "+e)
	}
	return p
}

func sinceOr(t *time.Time, now time.Time) time.Duration {
	if t == nil {
		return NodeSilentAfter
	}
	return now.Sub(*t)
}
