// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/service"
)

// flashOf is the flash message a response leaves ("kind=URL-encoded text"),
// or "".
func flashOf(rec *httptest.ResponseRecorder) string {
	for _, c := range rec.Result().Cookies() {
		if strings.HasSuffix(c.Name, "fc_flash") && c.MaxAge >= 0 {
			return c.Value
		}
	}
	return ""
}

func flashGet(root http.Handler, target string, cookie *http.Cookie, hx bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if hx {
		r.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, r)
	return rec
}

func TestFlashShownOnceFromTheCookie(t *testing.T) {
	root := testRoot(t)
	w := &Web{SecureCookies: true}
	rec := httptest.NewRecorder()
	w.redirect(rec, httptest.NewRequest("POST", "/x", nil), "/signup", "error", "Something <went> wrong, again")
	if rec.Header().Get("Location") != "/signup" {
		t.Fatalf("Location = %q: the message must stay out of the URL", rec.Header().Get("Location"))
	}
	c := rec.Result().Cookies()[0]
	if c.Name != "__Host-fc_flash" || !c.HttpOnly || !c.Secure || c.Path != "/" || c.Domain != "" {
		t.Fatalf("cookie %+v: want a host-only, HttpOnly, Secure __Host- cookie", c)
	}

	page := flashGet(root, "https://dashboard.fc.test/signup", &http.Cookie{Name: c.Name, Value: c.Value}, false)
	if !strings.Contains(page.Body.String(), "Something &lt;went&gt; wrong, again") {
		t.Error("the message isn't shown (escaped) on the next page")
	}
	cleared := false
	for _, k := range page.Result().Cookies() {
		cleared = cleared || (k.Name == c.Name && k.MaxAge < 0)
	}
	if !cleared {
		t.Error("the page doesn't clear the message, which would come back on reload")
	}

	// A poll (htmx) neither shows nor takes it.
	poll := flashGet(root, "https://dashboard.fc.test/signup", &http.Cookie{Name: c.Name, Value: c.Value}, true)
	if strings.Contains(poll.Body.String(), "went") || len(poll.Result().Cookies()) > 0 {
		t.Error("an htmx request took the message meant for the next page")
	}
}

func TestFlashNeverFromTheURL(t *testing.T) {
	root := testRoot(t)
	for _, q := range []string{"?error=Your+account+is+suspended", "?ok=Your+account+is+suspended", "?notice=Your+account+is+suspended"} {
		if body := flashGet(root, "https://dashboard.fc.test/signup"+q, nil, false).Body.String(); strings.Contains(body, "suspended") {
			t.Errorf("%s: a link put its own text on the page", q)
		}
	}
	// Positive control: a known notice code shows its fixed text.
	if body := flashGet(root, "https://fc.test/?notice=account-deleted", nil, false).Body.String(); !strings.Contains(body, "Your account and its apps were deleted.") {
		t.Error("?notice=account-deleted doesn't show its message")
	}
}

// A failed form comes back with 422, its error and what was typed.
func TestRenderInvalidKeepsTheForm(t *testing.T) {
	w := &Web{Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"} // no Svc: no notices to look up
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "https://dashboard.fc.test/apps", nil)
	rec := httptest.NewRecorder()
	data := map[string]any{"Regions": regionInfo{}, "Form": map[string]string{"name": "my-shop", "env": "KEY=value"}}
	w.renderInvalid(rec, r, "newapp", "New app", &auth.User{}, data, &service.InvalidError{Msg: "the repository must be public"})
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, `role="alert">the repository must be public`) ||
		!strings.Contains(body, `value="my-shop"`) || !strings.Contains(body, "KEY=value</textarea>") {
		t.Errorf("got %d, want 422 with the error and the values:\n%s", rec.Code, body)
	}
}
