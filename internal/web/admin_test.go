// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/sites"
)

// The Users page shows one page of a search, with links to the others, and
// never a list of every student's email (the old <datalist>).
func TestAdminUsersPage(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	users := &service.UserPage{Users: []service.UserSummary{{Email: "ada@uni.test", Plan: "student"}}, Total: 120, Page: 2, Pages: 3}
	var b bytes.Buffer
	p := page{Admin: &auth.Admin{ID: 1}, BaseDomain: "fc.test", sites: sites.For("fc.test"), Site: "admin", Nav: "admin",
		Data: map[string]any{"Users": users, "Query": "uni & co", "Prev": 1, "Next": 3, "Email": "ada@uni.test", "User": &users.Users[0], "Plans": []string{"free", "student"}}}
	if err := w.pages["admin"].ExecuteTemplate(&b, "layout.html", p); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"ada@uni.test", `value="uni &amp; co"`, `href="/?q=uni%20%26%20co&amp;page=1" rel="prev"`,
		`href="/?q=uni%20%26%20co&amp;page=3" rel="next"`, "Page 2 of 3", `<input type="hidden" name="email" value="ada@uni.test">`, "<option selected>student</option>", `aria-current="page">Users`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "<datalist") {
		t.Error("the page lists emails in a datalist")
	}
}
