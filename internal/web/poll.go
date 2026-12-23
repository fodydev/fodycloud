// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// Polled fragments (the runtime log every 5 s, an app's status) mostly come
// back unchanged, and students often browse on mobile data. Each answer
// carries its content's hash (ContentHashHeader); app.js sends back the
// hash it has, and an unchanged fragment is answered 204, which htmx
// doesn't swap. Not HTTP caching: logs mustn't stay in a shared computer's
// browser cache.

// ContentHashHeader carries a polled fragment's hash, both ways.
const ContentHashHeader = "FC-Content-Hash"

// unchanged sets body's hash on the response and, when the client already
// has that content, answers 204 and reports true.
func unchanged(rw http.ResponseWriter, r *http.Request, body []byte) bool {
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:12])
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set(ContentHashHeader, hash)
	if r.Header.Get(ContentHashHeader) == hash {
		rw.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}
