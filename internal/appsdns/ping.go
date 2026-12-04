// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package appsdns

import (
	"net/http"
	"strings"
)

// PingHandler answers a node's latency probe (https://<node>.ping.apps.<domain>/,
// see PingSuffix): an empty 204 the dashboard's page (origin) may time, to
// suggest the region closest to the student. Nothing is logged or stored.
func PingHandler(origin string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Timing-Allow-Origin", origin)
		h.Set("Vary", "Origin")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// IsHost says whether a request's Host header names host (port and case
// ignored).
func IsHost(reqHost, host string) bool {
	reqHost, _, _ = strings.Cut(reqHost, ":")
	return host != "" && strings.EqualFold(strings.TrimSuffix(reqHost, "."), host)
}
