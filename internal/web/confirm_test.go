// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
)

// formTag finds the opening <form> tag whose action is action.
func formTag(t *testing.T, html, action string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<form[^>]*action="` + regexp.QuoteMeta(action) + `"[^>]*>`).FindString(html)
	if m == "" {
		t.Fatalf("no form posting to %s", action)
	}
	return m
}

func appPage(t *testing.T, w *Web, app *service.App, extra map[string]any) string {
	t.Helper()
	limits := plans.Plan{MaxCustomDomains: 2, VolumeSize: "1 GB", DBSize: "1 GB", CacheMemory: "64 MB"}
	used := time.Now()
	services := []service.AppService{{Kind: "volume", UsedBytes: 120 << 20, MeasuredAt: &used}, {Kind: "postgres"}}
	ri := regionInfo{Multi: true, Labels: map[string]string{"eu": "Europe", "cm": "Cameroon"},
		Open: []service.Region{{Name: "eu", Label: "Europe"}, {Name: "cm", Label: "Cameroon"}}}
	data := map[string]any{"App": app, "Deployments": []*service.Deployment{}, "Env": map[string]string{"SECRET": "••••"},
		"EnvKeys": "SECRET", "Plan": &service.PlanInfo{Plan: "student", Limits: limits}, "Regions": ri,
		"Services": storageRows(services, limits), "MoveCopies": moveCopies(storageRows(services, limits)),
		"Form": newStackForm(app, "", "", nil), "Range": "24h", "Ranges": service.MetricRanges,
		"Tabs": appTabs, "State": appState(app), "Live": transitional(app, nil), "Posted": map[string]string{}}
	for k, v := range extra {
		data[k] = v
	}
	// Every tab of the app, one after the other.
	var b bytes.Buffer
	for _, tab := range appTabs {
		data["Tab"] = tab.ID
		p := page{User: &auth.User{Email: "ada@fc.test"}, BaseDomain: "fc.test", sites: sites.For("fc.test"), Site: "dashboard", Data: data}
		if err := w.pages[tab.Template].ExecuteTemplate(&b, "layout.html", p); err != nil {
			t.Fatal(tab.Template, err)
		}
	}
	return b.String()
}

// Every action that loses data, takes an app offline or breaks a client
// asks for confirmation first; the irreversible ones make the student type
// the app's name (still checked by the server without JS).
func TestRiskyActionsAskToConfirm(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	app := &service.App{Name: "shop", Status: "running", StackConfirmed: true, Region: "eu",
		Domains: []string{"shop.example.org"}, DomainStates: []service.AppDomain{{Hostname: "shop.example.org", Verified: true, HTTPS: service.HTTPSPending, URL: "http://shop.example.org"}},
		Deployment: &service.Deployment{ID: 4}}
	out := appPage(t, w, app, nil)
	for _, c := range []struct {
		action string
		typed  bool
	}{
		{"/apps/shop/restart", false}, {"/apps/shop/rollback", false}, {"/apps/shop/stop", false},
		{"/apps/shop/domains/remove", false}, {"/apps/shop/services/volume/delete", true},
		{"/apps/shop/move", true}, {"/apps/shop/delete", true},
	} {
		tag := formTag(t, out, c.action)
		if !strings.Contains(tag, "data-confirm=") {
			t.Errorf("%s doesn't ask to confirm: %s", c.action, tag)
		}
		if c.typed != strings.Contains(tag, `data-confirm-type="shop"`) {
			t.Errorf("%s: typed confirmation %v, want %v", c.action, !c.typed, c.typed)
		}
	}
	// Deleting a variable confirms; saving one warns when it replaces a value.
	if !strings.Contains(out, `data-confirm-title="Delete SECRET?"`) || !strings.Contains(out, `data-env-keys="SECRET"`) {
		t.Error("environment variables: no confirmation")
	}
	// Positive control: deploying needs none.
	if strings.Contains(formTag(t, out, "/apps/shop/deploy"), "data-confirm") {
		t.Error("Deploy latest asks to confirm")
	}
	for _, want := range []string{"120 MB of files and its database are copied", `<a href="/apps/shop/advanced#region">Move</a>`, "data-confirm-input"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}

	var b bytes.Buffer
	p := page{User: &auth.User{Email: "ada@fc.test"}, BaseDomain: "fc.test", sites: sites.For("fc.test"), Site: "dashboard",
		Data: map[string]any{"Plan": &service.PlanInfo{}, "Tokens": []auth.APIToken{{ID: 9, Name: "ci"}}, "HasPassword": true}}
	if err := w.pages["account"].ExecuteTemplate(&b, "layout.html", p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(formTag(t, b.String(), "/account/tokens/9/revoke"), "data-confirm=") ||
		!strings.Contains(formTag(t, b.String(), "/account/delete"), `data-confirm-type="ada@fc.test"`) {
		t.Error("account: revoking a token or deleting the account doesn't confirm")
	}
}

// While an app moves, its page shows the move's progress instead of the
// actions (which would be refused) and the Move form.
func TestAppPageDuringAMove(t *testing.T) {
	// (The header polls itself during the move; leaving it reloads the page.)
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	app := &service.App{Name: "shop", Status: "running", StackConfirmed: true, Region: "eu", Moving: true, Deployment: &service.Deployment{ID: 4}}
	move := &service.Deployment{ID: 5, Kind: "move", Status: "building", Region: "cm"}
	out := appPage(t, w, app, map[string]any{"Move": move})
	for _, want := range []string{"Moving to Cameroon", `<span class="status moving">moving</span>`, `aria-current="step">Rebuilding in Cameroon`,
		`hx-get="/apps/shop/head?tab=&shown=moving" hx-trigger="every 3s"`, "available after the move", "/apps/shop/deployments/5/log"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, gone := range []string{`action="/apps/shop/deploy"`, `action="/apps/shop/stop"`, `action="/apps/shop/move"`} {
		if strings.Contains(out, gone) {
			t.Errorf("during a move the page still has %s", gone)
		}
	}

	// After it: once an hour, the form waits.
	app.Moving = false
	next := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	out = appPage(t, w, app, map[string]any{"NextMove": &next})
	if strings.Contains(out, `action="/apps/shop/move"`) || !strings.Contains(out, "you can move this one again after") {
		t.Error("the Move form shows before the hour is over")
	}
	if !strings.Contains(appPage(t, w, app, nil), `action="/apps/shop/move"`) {
		t.Error("no Move form (the check above proves nothing)")
	}
}

// Elements toggled with the hidden attribute (the dialog's typed-name field,
// "Jump to latest", the inline confirmation field) are styled with display:
// flex or inline-flex, which beats the browser's own [hidden] rule; app.css
// must restore it.
func TestHiddenAttributeHides(t *testing.T) {
	css, err := staticFS.ReadFile("static/app.css")
	if err != nil || !strings.Contains(string(css), "label {") {
		t.Fatalf("static/app.css not read (%v)", err) // positive control
	}
	if !strings.Contains(string(css), "[hidden] { display: none !important; }") {
		t.Error("app.css doesn't force [hidden] to display: none")
	}
}
