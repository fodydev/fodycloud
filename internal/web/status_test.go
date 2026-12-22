// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// status.<domain> and this server's copy host serve the live page, only
// when the operator turned the status page on.
func TestStatusSite(t *testing.T) {
	stub := http.NotFoundHandler()
	get := func(w *Web, url string) *httptest.ResponseRecorder {
		t.Helper()
		if err := w.Init(); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		w.Root(stub, stub, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		return rec
	}
	off := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if rec := get(off, "https://status.fc.test/"); rec.Code != http.StatusNotFound {
		t.Errorf("status page off: %d, want 404", rec.Code)
	}
	on := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test", StatusPage: true, StatusCopyHost: "eu-1.status.apps.fc.test"}
	// No snapshot yet (the first one comes within 30 s of the start).
	if rec := get(on, "https://status.fc.test/"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no snapshot: %d, want 503", rec.Code)
	}
	if rec := get(on, "https://eu-1.status.apps.fc.test/status.json"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("copy host, no snapshot: %d, want 503", rec.Code)
	}
	if rec := get(on, "https://cm-1.status.apps.fc.test/"); rec.Code == http.StatusServiceUnavailable {
		t.Error("another server's copy host is served here")
	}
}

// Every page's footer links to the status page when it's on; students see
// the incidents of their regions above the page.
func TestStatusLinkAndNotices(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	render := func(p page) string {
		var b bytes.Buffer
		p.BaseDomain, p.sites, p.Site = "fc.test", sites.For("fc.test"), "dashboard"
		p.Data = map[string]any{"Apps": []*service.App{}, "Plan": nil, "Regions": regionInfo{}}
		if err := w.pages["apps"].ExecuteTemplate(&b, "layout.html", p); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if out := render(page{User: &auth.User{}}); strings.Contains(out, ">Status</a>") || strings.Contains(out, "data-notice") {
		t.Error("a status link or notice without a status page or incidents")
	}
	ends := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	out := render(page{User: &auth.User{}, StatusURL: "https://status.fc.test/", Notices: []statuspage.Incident{
		{Kind: "incident", Title: "Builds stalled", Regions: []string{"Cameroon"}, Status: "investigating"},
		{Kind: "maintenance", Title: "Database upgrade", Status: "scheduled", StartsAt: ends.Add(-2 * time.Hour), EndsAt: &ends},
	}})
	for _, want := range []string{`<a href="https://status.fc.test/">Status</a>`, "Ongoing incident in Cameroon:</strong> Builds stalled",
		"Planned maintenance:</strong> Database upgrade", `(<time datetime="2026-12-05T00:00:00Z" data-local="">2026-12-05 00:00 UTC</time> to <time datetime="2026-12-05T02:00:00Z" data-local="">2026-12-05 02:00 UTC</time>)`, `· <a href="https://status.fc.test/">Status page</a>`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// The admins' status page shows each server's problems and the incident forms.
func TestAdminStatusPage(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	no := false
	now := time.Now()
	d := &service.Diagnostics{
		Servers: []service.ServerHealth{
			{Node: service.Node{Name: "eu-1", Primary: true, Reachable: true}, Health: &health.Report{At: now, DiskPercent: 40, CPUs: 2}, HealthAt: &now, Problems: []string{}},
			{Node: service.Node{Name: "cm-1", Region: "cm"}, Health: &health.Report{At: now, AppsDB: &no}, Problems: []string{"unreachable: no heartbeat for 3 min or more"}},
		},
		Stuck: []service.StuckJob{{ID: 7, App: "shop", Node: "cm-1", Kind: "build", Status: "queued", Since: now}},
	}
	var b bytes.Buffer
	p := page{Admin: &auth.Admin{ID: 1}, BaseDomain: "fc.test", sites: sites.For("fc.test"), Site: "admin", Nav: "status_admin",
		Data: map[string]any{"Diag": d, "Regions": []service.Region{{Name: "cm", Label: "Cameroon"}},
			"Incidents": []statuspage.Incident{{ID: 3, Kind: "incident", Title: "Builds stalled", Status: "investigating",
				Updates: []statuspage.Update{{Status: "investigating", Body: "Looking", At: now}}}}}}
	if err := w.pages["status_admin"].ExecuteTemplate(&b, "layout.html", p); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"unreachable: no heartbeat", "PostgreSQL down", "#7 shop on cm-1", `action="/incidents/3/updates"`,
		`name="regions" value="cm"`, "Plan a maintenance", `<option value="investigating" selected>Investigating</option>`, `href="/status" aria-current="page"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}
