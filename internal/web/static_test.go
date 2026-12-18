// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Assets named by their current hash are kept a year; others a day, so an
// old or unversioned URL never pins a stale file.
func TestStaticCaching(t *testing.T) {
	h := cacheStatic(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	cases := map[string]string{
		funcs["asset"].(func(string) string)("app.css"): "public, max-age=31536000, immutable",
		"/static/app.css?v=00000000":                    "public, max-age=86400",
		"/static/app.css":                               "public, max-age=86400",
		"/static/brand/emblem.svg":                      "public, max-age=86400",
	}
	for url, want := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		if got := rec.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: Cache-Control %q, want %q", url, got, want)
		}
	}
}
