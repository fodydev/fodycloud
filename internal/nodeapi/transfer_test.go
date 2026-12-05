// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/node"
)

// mover is a node whose volume export writes data and whose import keeps
// what it read (or fails after failAfter bytes).
type mover struct {
	node.Runtime
	data      []byte
	got       bytes.Buffer
	failAfter int
}

func (m *mover) ExportVolume(ctx context.Context, _ string, w io.Writer) error {
	_, err := io.Copy(w, bytes.NewReader(m.data))
	return err
}

func (m *mover) ImportVolume(_ context.Context, _ string, r io.Reader) error {
	if m.failAfter > 0 {
		io.CopyN(&m.got, r, int64(m.failAfter)) //nolint:errcheck
		return errors.New("disk quota exceeded")
	}
	_, err := io.Copy(&m.got, r)
	return err
}

// twoNodes runs one hub and the agents of et-1 and cm-1.
func twoNodes(t *testing.T, et, cm node.Runtime) (*Hub, *httptest.Server) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Hub{Log: log, PollWait: 200 * time.Millisecond, PickupTimeout: 2 * time.Second,
		Auth: func(_ context.Context, tok string) (string, error) {
			if n, ok := strings.CutPrefix(tok, "fcn_"); ok {
				return n, nil
			}
			return "", errors.New("unknown token")
		}}
	srv := httptest.NewServer(h.Handler())
	ctx, cancel := context.WithCancel(context.Background())
	for name, rt := range map[string]node.Runtime{"et-1": et, "cm-1": cm} {
		a := &Agent{URL: srv.URL, Token: "fcn_" + name, Version: "v-test", Runtime: rt, Log: log, FlushEvery: 20 * time.Millisecond}
		go a.Run(ctx)
	}
	t.Cleanup(func() { cancel(); srv.Close() })
	return h, srv
}

// relay pipes one node's export into another's import, like the worker.
func relay(ctx context.Context, src, dst node.Runtime) (exportErr, importErr error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := src.ExportVolume(ctx, "shop", pw)
		pw.CloseWithError(err)
		done <- err
	}()
	importErr = dst.ImportVolume(ctx, "shop", pr)
	pr.CloseWithError(errors.Join(importErr, io.ErrClosedPipe))
	return <-done, importErr
}

// An app's data crosses from one node to another through the control
// plane, in chunks, intact.
func TestTransferBetweenNodes(t *testing.T) {
	data := make([]byte, 2*ChunkSize+12345)
	for i := range data {
		data[i] = byte(i * 7)
	}
	et, cm := &mover{data: data}, &mover{}
	h, _ := twoNodes(t, et, cm)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if eerr, ierr := relay(ctx, h.Runtime("et-1"), h.Runtime("cm-1")); eerr != nil || ierr != nil {
		t.Fatalf("export: %v, import: %v", eerr, ierr)
	}
	if sha256.Sum256(cm.got.Bytes()) != sha256.Sum256(data) {
		t.Fatalf("received %d bytes, not the %d sent", cm.got.Len(), len(data))
	}
	h.mu.Lock()
	left := len(h.transfers)
	h.mu.Unlock()
	if left != 0 {
		t.Errorf("%d transfers left after the move", left)
	}
}

// A failing import stops the export (nothing hangs), with both errors. The
// export is longer than what the relay reads ahead (2 chunks queued in the
// hub, 1 in its reader, 1 in the new server's download, 1 being imported):
// a shorter one may legitimately finish before the import fails.
func TestTransferFailureStopsBothSides(t *testing.T) {
	data := make([]byte, 10*ChunkSize)
	et, cm := &mover{data: data}, &mover{failAfter: ChunkSize / 2}
	h, _ := twoNodes(t, et, cm)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	eerr, ierr := relay(ctx, h.Runtime("et-1"), h.Runtime("cm-1"))
	if ierr == nil || !strings.Contains(ierr.Error(), "disk quota exceeded") {
		t.Errorf("import error = %v, want the new server's", ierr)
	}
	if eerr == nil {
		t.Error("the export finished although the import failed")
	}
	if ctx.Err() != nil {
		t.Error("the transfer hung until the deadline")
	}
}

// A node can't read or write another node's transfer; a retried chunk is
// written once.
func TestTransferChunks(t *testing.T) {
	h := &Hub{Auth: func(_ context.Context, tok string) (string, error) { return strings.TrimPrefix(tok, "fcn_"), nil }}
	var got bytes.Buffer
	up := &transfer{id: "up1", node: "et-1", up: true, w: &got, next: 1}
	down := &transfer{id: "down1", node: "cm-1", chunks: make(chan chunk, 1)}
	down.chunks <- chunk{data: []byte("all of it"), last: true}
	h.addTransfer(up)
	h.addTransfer(down)
	do := func(method, path, node, body string, last bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer fcn_"+node)
		if last {
			r.Header.Set("Fc-Last", "1")
		}
		rec := httptest.NewRecorder()
		h.Handler().ServeHTTP(rec, r)
		return rec
	}
	if rec := do("PUT", "/v1/transfers/up1/1", "cm-1", "x", false); rec.Code != http.StatusGone {
		t.Errorf("another node's upload: %d, want 410", rec.Code)
	}
	if rec := do("GET", "/v1/transfers/down1/1", "et-1", "", false); rec.Code != http.StatusGone {
		t.Errorf("another node's download: %d, want 410", rec.Code)
	}
	if rec := do("GET", "/v1/transfers/up1/1", "et-1", "", false); rec.Code != http.StatusGone {
		t.Errorf("downloading an upload: %d, want 410", rec.Code)
	}
	for _, step := range []struct {
		seq, body string
		want      int
	}{{"2", "b", http.StatusConflict}, {"1", "a", http.StatusNoContent}, {"1", "a", http.StatusNoContent}, {"2", "b", http.StatusNoContent}} {
		if rec := do("PUT", "/v1/transfers/up1/"+step.seq, "et-1", step.body, false); rec.Code != step.want {
			t.Errorf("PUT chunk %s: %d, want %d", step.seq, rec.Code, step.want)
		}
	}
	if got.String() != "ab" {
		t.Errorf("upload wrote %q, want each chunk once (ab)", got.String())
	}
	for range 2 { // the second GET is a retry: the same chunk again
		rec := do("GET", "/v1/transfers/down1/1", "cm-1", "", false)
		if rec.Code != http.StatusOK || rec.Body.String() != "all of it" || rec.Header().Get("Fc-Last") != "1" {
			t.Errorf("GET chunk 1: %d %q last=%q", rec.Code, rec.Body.String(), rec.Header().Get("Fc-Last"))
		}
	}
	if rec := do("PUT", "/v1/transfers/up1/3", "et-1", strings.Repeat("x", ChunkSize+1), false); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized chunk: %d, want 413", rec.Code)
	}
}
