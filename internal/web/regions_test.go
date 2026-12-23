// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
)

// The region picker and the apps' region show only on platforms with
// several regions: single-server installs see no change.
func TestRegionPicker(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	apps := []*service.App{{Name: "shop", Region: "cm"}}
	form := map[string]string{"branch": "main"}
	// The apps list (its region column) followed by the New app page (its picker).
	render := func(ri regionInfo) string {
		var b bytes.Buffer
		for _, name := range []string{"apps", "newapp"} {
			p := page{User: &auth.User{}, BaseDomain: "fc.test", sites: sites.For("fc.test"), Site: "dashboard",
				Data: map[string]any{"Apps": apps, "Plan": nil, "Regions": ri, "Form": form}}
			if err := w.pages[name].ExecuteTemplate(&b, "layout.html", p); err != nil {
				t.Fatal(err)
			}
		}
		return b.String()
	}
	one := render(regionInfo{Open: []service.Region{{Name: "main", Label: "Main"}}, Labels: map[string]string{"main": "Main"}})
	if strings.Contains(one, "data-region-picker") || strings.Contains(one, "<th>Region</th>") {
		t.Error("a single region shows a picker or a region column")
	}
	if !strings.Contains(one, `name="repo_url"`) {
		t.Fatal("the new-app form is missing (the checks above prove nothing)")
	}
	ri := regionInfo{Multi: true, Labels: map[string]string{"eu": "Europe", "cm": "Cameroon"}, Open: []service.Region{
		{Name: "eu", Label: "Europe", PingURL: "https://eu-1.ping.apps.fc.test/"},
		{Name: "cm", Label: "Cameroon", PingURL: "https://cm-1.ping.apps.fc.test/"}}}
	two := render(ri)
	for _, want := range []string{`<select name="region" data-region-picker>`, `<option value="cm" data-ping="https://cm-1.ping.apps.fc.test/">Cameroon</option>`,
		"<th>Region</th>", `<td data-label="Region">Cameroon</td>`, "/docs/user/choose-a-region"} {
		if !strings.Contains(two, want) {
			t.Errorf("two regions: missing %s", want)
		}
	}
	// The form back after an error: what was typed, and the region chosen.
	form = map[string]string{"name": "my-shop", "repo_url": "https://github.com/a/b", "branch": "dev", "region": "cm", "env": "A=1\nB=<2>"}
	back := render(ri)
	for _, want := range []string{`value="my-shop"`, `value="https://github.com/a/b"`, `value="dev"`, "A=1\nB=&lt;2&gt;</textarea>",
		`data-region-picker data-region-chosen>`, `data-ping="https://cm-1.ping.apps.fc.test/" selected>Cameroon`} {
		if !strings.Contains(back, want) {
			t.Errorf("form after an error: missing %s", want)
		}
	}
	form = map[string]string{"branch": "main"}
	// Several regions, but one open: no picker (the app goes to that one).
	ri.Open = ri.Open[:1]
	if strings.Contains(render(ri), "data-region-picker") {
		t.Error("a picker with a single open region")
	}
}

// The latency probe answers on this server's ping host only, for the
// dashboard's origin, and app hosts still reach the wake page.
func TestPingHost(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test", PingHost: "eu-1.ping.apps.fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	stub := http.NotFoundHandler()
	root := w.Root(stub, stub, nil)
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://eu-1.ping.apps.fc.test/", nil))
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "https://dashboard.fc.test" {
		t.Fatalf("ping: %d %v", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	root.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://cm-1.ping.apps.fc.test/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("another node's ping host: %d, want 404", rec.Code)
	}
}

// The admin panel's Servers page lists regions and servers; moving apps is
// offered only when there are several servers.
func TestAdminServersCard(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	regions := []service.Region{{Name: "eu", Label: "Europe", Status: "open"}, {Name: "cm", Label: "Cameroon", Status: "closed"}}
	render := func(nodes []service.Node) string {
		var b bytes.Buffer
		p := page{Admin: &auth.Admin{ID: 1}, BaseDomain: "fc.test", sites: sites.For("fc.test"), Site: "admin",
			Data: map[string]any{"Regions": regions, "RegionLabels": regionLabels(regions), "Nodes": nodes}}
		if err := w.pages["admin_servers"].ExecuteTemplate(&b, "layout.html", p); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if one := render([]service.Node{{Name: "eu-1", Primary: true}}); strings.Contains(one, "Move an app") || !strings.Contains(one, "eu-1") {
		t.Error("a single server: Move an app shows, or the server doesn't")
	}
	out := render([]service.Node{{Name: "eu-1", Region: "eu", Primary: true, Status: "active"},
		{Name: "cm-1", Region: "cm", Status: "draining", AppNames: []string{"shop"}}})
	// A draining server lists its apps, each with a Move button to an
	// active server; closing, draining and moving ask to confirm.
	for _, want := range []string{"Move an app", "Close to new apps", `value="open"><button class="link">Open`, "Activate", "unreachable",
		`<input type="hidden" name="app" value="shop">`, `<option value="eu-1">eu-1 (Europe)</option>`, `data-confirm-title="Close Europe to new apps?"`,
		`data-confirm-type="eu-1"`, `data-confirm-type-from="app"`, `<td>Cameroon</td>`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}
