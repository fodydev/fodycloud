// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package statuspage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func snapshot(regions ...Region) *Snapshot {
	resolved := t0.Add(-time.Hour)
	return &Snapshot{GeneratedAt: t0, Status: Degraded, Regions: regions,
		Platform: []Component{{ID: "web", Name: "Dashboard & API", Status: Operational}},
		Incidents: []Incident{
			{ID: 1, Kind: "incident", Title: "Slow builds in Cameroon", Impact: Degraded, Regions: []string{"Cameroon"}, StartsAt: t0,
				Updates: []Update{{Status: "investigating", Body: "Builds wait <longer> than usual.", At: t0}}},
			{ID: 2, Kind: "incident", Title: "Email delays", Impact: Degraded, StartsAt: t0.Add(-2 * time.Hour), ResolvedAt: &resolved,
				Updates: []Update{{Status: "resolved", Body: "Fixed.", At: resolved}}},
		},
		Copies: []Copy{{Region: "Cameroon", URL: "https://cm-1.status.apps.fodycloud.example/"}},
	}
}

func region(name, label string, l Level) Region {
	return Region{Name: name, Label: label, Status: l, Components: []Component{
		{ID: "hosting", Name: "App hosting", Status: l, History: []Day{{Date: "2026-12-03", Status: Operational, Uptime: 100}, {Date: "2026-12-04", Status: l, Uptime: 99.5}}},
	}}
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestPage(t *testing.T) {
	s := snapshot(region("eu", "Europe", Operational), region("cm", "Cameroon", Degraded))
	h := Handler(func() *Snapshot { return s }, Options{Now: func() time.Time { return t0.Add(10 * time.Minute) }})
	rec := get(t, h, "/")
	body := rec.Body.String()
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "public, max-age=30" {
		t.Fatalf("status %d, cache %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	for _, want := range []string{"Some systems are degraded", "<h2>Europe", "<h2>Cameroon", "Slow builds in Cameroon",
		"Builds wait &lt;longer&gt; than usual.", "Past incidents", "Email delays", "cm-1.status.apps.fodycloud.example",
		`title="2026-12-04: Degraded, 99.50% up"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The live page is never stale, however old (the control plane serves it).
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "default-src 'none'; style-src 'self'") {
		t.Errorf("CSP %q", csp)
	}
	if strings.Contains(body, "<script") || strings.Contains(body, "hasn't reported") || strings.Contains(body, "style=") {
		t.Error("the page has a script, inline style, or a stale banner")
	}

	// One region: no region headings.
	one := snapshot(region("eu", "Europe", Operational))
	if body := get(t, Handler(func() *Snapshot { return one }, Options{}), "/").Body.String(); strings.Contains(body, "<h2>Europe") || strings.Contains(body, "<h2>Platform") {
		t.Error("a single region has headings")
	}

	rec = get(t, h, "/status.json")
	var v struct {
		Status  Level
		Regions []Region
		Stale   bool
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v.Status != Degraded || len(v.Regions) != 2 || v.Stale {
		t.Errorf("status.json: %v %+v", err, v)
	}
	if get(t, h, "/status.css").Code != 200 || get(t, h, "/other").Code != 404 {
		t.Error("stylesheet missing or unknown path served")
	}

	// Not known yet.
	none := Handler(func() *Snapshot { return nil }, Options{})
	if rec := get(t, none, "/"); rec.Code != 503 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("no snapshot: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
}

func TestCopy(t *testing.T) {
	s := snapshot(region("eu", "Europe", Operational), region("cm", "Cameroon", Operational))
	now := t0.Add(time.Minute)
	h := Handler(func() *Snapshot { return s }, Options{Region: "cm", Now: func() time.Time { return now }})
	if body := get(t, h, "/").Body.String(); strings.Contains(body, "hasn't reported") || !strings.Contains(body, "A copy served by the server in Cameroon") {
		t.Error("a fresh copy: wrong banner")
	}
	now = t0.Add(3 * time.Minute)
	body := get(t, h, "/").Body.String()
	if !strings.Contains(body, "FodyCloud's main server hasn't reported since 10:00 UTC, 4 Dec. This is the last status it published, served by the server in Cameroon. This server is up.") {
		t.Errorf("stale copy without its banner:\n%s", body)
	}
	if !strings.Contains(get(t, h, "/status.json").Body.String(), `"stale":true,"served_by":"Cameroon"`) {
		t.Error("status.json of a stale copy doesn't say so")
	}
}

func TestWorst(t *testing.T) {
	if Worst() != Unknown || Worst(Operational, Maintenance) != Maintenance || Worst(Degraded, Down, Operational) != Down || Worst(Unknown, Operational) != Operational {
		t.Error("Worst")
	}
}
