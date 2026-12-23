// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/service"
)

func post(form url.Values) *http.Request {
	r := httptest.NewRequest("POST", "/apps/shop/x", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ParseForm() //nolint:errcheck
	return r
}

// After an action the student goes back to the tab its form is on; the
// header's actions say which tab they were posted from.
func TestActionTab(t *testing.T) {
	for _, c := range []struct {
		path string
		form url.Values
		want string
	}{
		{"env", nil, "/apps/shop/settings"},
		{"health-check", nil, "/apps/shop/settings"},
		{"services/volume/delete", nil, "/apps/shop/settings"},
		{"domains/remove", nil, "/apps/shop/domains"},
		{"delete", nil, "/apps/shop/advanced"},
		{"deploy", nil, "/apps/shop"},
		{"stop", url.Values{"tab": {"logs"}}, "/apps/shop/logs"},
		{"stack", url.Values{"tab": {"settings"}}, "/apps/shop/settings"},
		{"stop", url.Values{"tab": {"nope"}}, "/apps/shop"}, // unknown: Overview
	} {
		if got := tabURL("shop", actionTab(c.path, post(c.form))); got != c.want {
			t.Errorf("%s %v: %s, want %s", c.path, c.form, got, c.want)
		}
	}
}

func TestHeaderPollsOnlyWhileTransitional(t *testing.T) {
	running := &service.App{Status: "running"}
	if transitional(running, &service.Deployment{Status: "running"}) {
		t.Error("a settled app polls")
	}
	for _, a := range []*service.App{{Status: "detecting"}, {Status: "building"}, {Status: "running", Moving: true}} {
		if !transitional(a, nil) {
			t.Errorf("%s (moving %v) doesn't poll", a.Status, a.Moving)
		}
	}
	if !transitional(running, &service.Deployment{Status: "queued"}) {
		t.Error("a queued deployment doesn't poll")
	}
	if !anyTransitional([]*service.App{running, {Status: "building"}}) || anyTransitional([]*service.App{running}) {
		t.Error("anyTransitional")
	}
	// Leaving the analysis or a move reloads the page (their cards go);
	// a build finishing only swaps the header.
	for _, c := range []struct {
		shown, state string
		want         bool
	}{{"detecting", "review", true}, {"moving", "running", true}, {"moving", "moving", false}, {"building", "running", false}} {
		if needsReload(c.shown, c.state) != c.want {
			t.Errorf("needsReload(%s, %s) = %v", c.shown, c.state, !c.want)
		}
	}
}

// A failed form's values come back, never a password or a typed
// confirmation.
func TestPostedValues(t *testing.T) {
	got := postedValues(post(url.Values{"hostname": {"www.a.org"}, "password": {"hunter2"}, "confirm": {"shop"}}))
	if got["hostname"] != "www.a.org" || got["password"] != "" || got["confirm"] != "" {
		t.Errorf("postedValues = %v", got)
	}
}

// A fixed page under /apps/ would hide an app of the same name: every one
// must be a reserved app name.
func TestFixedAppsPagesAreReservedNames(t *testing.T) {
	src, err := os.ReadFile("dashboard.go")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`"GET /apps/([a-z-]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(found) == 0 {
		t.Fatal("no fixed page found (GET /apps/new should be one)") // positive control
	}
	for _, m := range found {
		if service.ValidateAppName(m[1]) == nil {
			t.Errorf("/apps/%s hides an app named %q: reserve the name", m[1], m[1])
		}
	}
}
