// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
)

// On small screens the header's links and account fold into a menu: the
// toggle controls #topmenu, which holds the nav and Log out. js-on.js marks
// the page before it is drawn (the only script without defer), so the menu
// never flashes open; it is hashed and kept a year like the others.
func TestHeaderMenu(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	p := page{User: &auth.User{Email: "ada@fc.test"}, BaseDomain: "fc.test", sites: sites.For("fc.test"), Site: "dashboard", Nav: "apps",
		Data: map[string]any{"Apps": []*service.App{}, "Regions": regionInfo{}}}
	if err := w.pages["apps"].ExecuteTemplate(&b, "layout.html", p); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, `<button class="menu-toggle" type="button" aria-controls="topmenu" aria-expanded="false" aria-label="Menu">`) {
		t.Error("no menu toggle")
	}
	menu := regexp.MustCompile(`(?s)<div class="topmenu" id="topmenu">.*?</header>`).FindString(out)
	if !strings.Contains(menu, `<nav class="topnav"`) || !strings.Contains(menu, "Log out") || !strings.Contains(menu, "Account &amp; API") {
		t.Errorf("#topmenu doesn't hold the nav and Log out: %q", menu)
	}
	if !strings.Contains(out, `<span class="wordmark">`) {
		t.Error("the FodyCloud text is gone from the header")
	}
	scripts := regexp.MustCompile(`<script src="([^"]+)"( defer)?>`).FindAllStringSubmatch(out, -1)
	if len(scripts) < 3 || !strings.HasPrefix(scripts[0][1], "/static/js-on.js?v=") || scripts[0][2] != "" {
		t.Fatalf("js-on.js isn't the first, blocking script: %v", scripts)
	}
	for _, s := range scripts[1:] {
		if s[2] == "" {
			t.Errorf("%s blocks the first paint", s[1])
		}
	}
	rec := httptest.NewRecorder()
	cacheStatic(w.staticHandler()).ServeHTTP(rec, httptest.NewRequest("GET", scripts[0][1], nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `classList.add("js")`) ||
		!strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("js-on.js: %d %q %q", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
}
