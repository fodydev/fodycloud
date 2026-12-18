// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/fodydev/fodycloud/internal/fsutil"
	"github.com/fodydev/fodycloud/internal/periodic"
)

// The apps' custom domains and certificates reach each node's Traefik as a
// file (service.ServerTLS) that the agent fetches: GET /v1/tls, with the
// etag of its copy, every tlsEvery.
const (
	tlsEvery = 15 * time.Second
	maxTLS   = 16 << 20
	// TLSFile is the file's name in Traefik's dynamic directory
	// (service.TLSFile).
	TLSFile = "fodycloud-apps-tls.yml"
	// TLSWakeService is the node's Traefik service of the wake page
	// (wake.yml), for the custom domains of its sleeping apps.
	TLSWakeService = "node-wake@file"
)

func (h *Hub) tls(w http.ResponseWriter, r *http.Request, node string) {
	b, _, err := h.TLS(r.Context(), node, TLSWakeService)
	if err != nil {
		h.Log.Error("Traefik TLS file", "node", node, "err", err)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	etag := tlsETag(b)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Write(b) //nolint:errcheck
}

// tlsETag identifies a TLS file's content.
func tlsETag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

// syncTLS keeps the node's Traefik file up to date; Traefik watches the
// directory. The file holds private keys: mode 600.
func (a *Agent) syncTLS(ctx context.Context) {
	path := filepath.Join(a.TraefikDir, TLSFile)
	etag := ""
	if b, err := os.ReadFile(path); err == nil {
		etag = tlsETag(b)
	}
	periodic.Every(ctx, tlsEvery, periodic.Logged(a.Log, "Traefik TLS file", func(ctx context.Context) error {
		b, err := a.fetchIfChanged(ctx, "Traefik TLS file", "/v1/tls", etag, maxTLS)
		if err != nil || b == nil {
			return err
		}
		if err := fsutil.WriteFileAtomic(path, b, 0o600); err != nil {
			return err
		}
		etag = tlsETag(b)
		a.Log.Info("Traefik TLS file updated")
		return nil
	}))
}
