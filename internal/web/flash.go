// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Flash messages ("Plan updated", an error after a form) are shown once,
// on the page a form redirects to. They travel in a host-only cookie, never
// in the URL: a link with ?error=… would let anyone put their own words in
// the real dashboard's alert box (phishing), and the text would come back
// on every reload and land in the access log.

const flashMax = 1000 // characters of message kept

// flashCookie is the cookie of the message to show on the next page.
func (w *Web) flashCookie() string { return w.hostCookie("fc_flash") }

// redirect sends the browser to path on the same site, with a message of
// kind "ok" or "error" shown once there (none when msg is empty).
func (w *Web) redirect(rw http.ResponseWriter, r *http.Request, path, kind, msg string) {
	if msg != "" {
		if len(msg) > flashMax {
			msg = msg[:flashMax]
		}
		// URL-encoded: a cookie value can't hold spaces, commas or quotes.
		w.setHostCookie(rw, w.flashCookie(), kind+"="+url.QueryEscape(msg), time.Minute)
	}
	http.Redirect(rw, r, path, http.StatusSeeOther)
}

// takeFlash returns the message the last redirect left, and clears it.
func (w *Web) takeFlash(rw http.ResponseWriter, r *http.Request) (ok, errText string) {
	c, err := r.Cookie(w.flashCookie())
	if err != nil {
		return "", ""
	}
	w.clearHostCookie(rw, w.flashCookie())
	kind, enc, _ := strings.Cut(c.Value, "=")
	msg, err := url.QueryUnescape(enc)
	if err != nil || len(msg) > flashMax {
		return "", ""
	}
	switch kind {
	case "ok":
		return msg, ""
	case "error":
		return "", msg
	}
	return "", ""
}

// notices are the messages a redirect to another site can show, by code
// (?notice=…): a host-only cookie doesn't follow, and only these fixed
// texts can be shown that way.
var notices = map[string]string{
	"account-deleted": "Your account and its apps were deleted.",
}
