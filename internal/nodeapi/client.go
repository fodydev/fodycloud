// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// The agent's requests to the control plane. Every request carries the
// node's token; the hub's timing they depend on is in hub.go.
const (
	// pollTimeout bounds a poll, which the hub answers within its PollWait
	// (25 s), under ResponseHeaderTimeout.
	pollTimeout = 45 * time.Second
	// requestTimeout bounds the other requests but transfer chunks.
	requestTimeout = 30 * time.Second
	// chunkTimeout bounds a transfer chunk, under Traefik's 60 s.
	chunkTimeout = 55 * time.Second
)

// ResponseHeaderTimeout is the agent's HTTP client's: longer than the
// hub's PollWait and chunkWait, so long polls aren't cut.
const ResponseHeaderTimeout = 40 * time.Second

func (a *Agent) client() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return http.DefaultClient
}

// request sends an authenticated request to the control plane's node API,
// with the given extra headers.
func (a *Agent) request(ctx context.Context, method, path string, body []byte, header map[string]string) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(a.URL, "/")+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	return a.client().Do(req)
}

func (a *Agent) post(ctx context.Context, path, ctype string, body []byte) (*http.Response, error) {
	return a.request(ctx, http.MethodPost, path, body, map[string]string{"Content-Type": ctype})
}

// send posts v as JSON, expecting 204 No Content (health reports, alerts).
func (a *Agent) send(ctx context.Context, what, path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := a.post(rctx, path, "application/json", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return httpError(what, resp)
	}
	return nil
}

// fetchIfChanged gets path unless the control plane still has etag (the
// ETag of the copy the agent has): the body, at most limit bytes, or nil
// when unchanged.
func (a *Agent) fetchIfChanged(ctx context.Context, what, path, etag string, limit int64) ([]byte, error) {
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	header := map[string]string{}
	if etag != "" {
		header["If-None-Match"] = etag
	}
	resp, err := a.request(rctx, http.MethodGet, path, nil, header)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil, nil
	case http.StatusOK:
		b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return b, nil
	}
	return nil, httpError(what, resp)
}

// httpError describes an unexpected answer: its status and the start of
// its body.
func httpError(what string, resp *http.Response) error {
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("%s: HTTP %d: %s", what, resp.StatusCode, strings.TrimSpace(string(msg)))
}
