// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Transfers stream an app's data between servers while it moves (its
// volume, its database). A node never talks to another node: the old one
// uploads the stream to the control plane, which relays it, in memory, to
// whoever reads it (the new node's download, or the control plane's own
// server). Requests through Traefik end after 60 s, so the stream travels
// in numbered chunks of ChunkSize, each retried on its own: a network blip
// costs one chunk, not the move.
//
//	PUT /v1/transfers/{id}/{seq}   chunk seq (1, 2, …) of an upload; "Fc-Last: 1" on the last
//	GET /v1/transfers/{id}/{seq}   chunk seq of a download: 200 (+ Fc-Last), or 202 "not ready yet, ask again"

// ChunkSize is the size of a transfer's chunks: small enough to cross a
// slow intercontinental link well within Traefik's 60 s.
const ChunkSize = 2 << 20

// chunkWait is how long a download request waits for its chunk.
const chunkWait = 20 * time.Second

// errTransferGone is the answer to a transfer that ended on the other side.
var errTransferGone = errors.New("the transfer was cancelled by the control plane")

type transfer struct {
	id   string
	node string
	up   bool

	mu sync.Mutex
	// upload: chunks are written to w in order.
	w        io.Writer
	next     int // the next chunk expected (upload) or the last one sent (download)
	complete bool
	// download: chunks are read ahead from the reader by a goroutine.
	chunks chan chunk
	cur    chunk
	failed error
}

type chunk struct {
	data []byte
	last bool
	err  error
}

func (h *Hub) addTransfer(t *transfer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.transfers == nil {
		h.transfers = map[string]*transfer{}
	}
	h.transfers[t.id] = t
}

func (h *Hub) dropTransfer(id string) {
	h.mu.Lock()
	delete(h.transfers, id)
	h.mu.Unlock()
}

// transferOf returns the transfer id of node in the given direction.
func (h *Hub) transferOf(node, id string, up bool) *transfer {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.transfers[id]
	if t == nil || t.node != node || t.up != up {
		return nil
	}
	return t
}

// upload runs op on node, which streams its output into w through PUT
// chunks.
func (r remote) upload(ctx context.Context, op string, a args, w io.Writer) error {
	t := &transfer{id: newID(), node: r.node, up: true, w: w, next: 1}
	r.h.addTransfer(t)
	defer r.h.dropTransfer(t.id)
	a.Transfer = t.id
	if err := r.do(ctx, op, a, nil, nil); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.complete {
		return fmt.Errorf("%s: the transfer from node %s is incomplete", op, r.node)
	}
	return nil
}

// download runs op on node, which reads rd through GET chunks.
func (r remote) download(ctx context.Context, op string, a args, rd io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t := &transfer{id: newID(), node: r.node, chunks: make(chan chunk, 2)}
	go readChunks(ctx, rd, t.chunks)
	r.h.addTransfer(t)
	defer r.h.dropTransfer(t.id)
	a.Transfer = t.id
	return r.do(ctx, op, a, nil, nil)
}

// readChunks reads rd ahead, ChunkSize at a time.
func readChunks(ctx context.Context, rd io.Reader, out chan<- chunk) {
	for {
		buf := make([]byte, ChunkSize)
		n, err := io.ReadFull(rd, buf)
		c := chunk{data: buf[:n]}
		switch {
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			c.last = true
		case err != nil:
			c.err = err
		}
		select {
		case out <- c:
		case <-ctx.Done():
			return
		}
		if c.last || c.err != nil {
			return
		}
	}
}

func chunkSeq(r *http.Request) (int, bool) {
	n, err := strconv.Atoi(r.PathValue("seq"))
	return n, err == nil && n > 0
}

// putChunk receives chunk seq of an upload. A chunk already received (the
// agent retried after a lost answer) is acknowledged again.
func (h *Hub) putChunk(w http.ResponseWriter, r *http.Request, node string) {
	t := h.transferOf(node, r.PathValue("id"), true)
	seq, ok := chunkSeq(r)
	if t == nil || !ok {
		http.Error(w, "no such transfer", http.StatusGone)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, ChunkSize+1))
	if err != nil {
		http.Error(w, "bad chunk", http.StatusBadRequest)
		return
	}
	if len(data) > ChunkSize {
		http.Error(w, "chunk too large", http.StatusRequestEntityTooLarge)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.failed != nil:
		http.Error(w, t.failed.Error(), http.StatusGone)
		return
	case seq < t.next || t.complete:
		w.WriteHeader(http.StatusNoContent)
		return
	case seq > t.next:
		http.Error(w, fmt.Sprintf("expected chunk %d", t.next), http.StatusConflict)
		return
	}
	if _, err := t.w.Write(data); err != nil {
		// The reading side failed (e.g. the new server's import).
		t.failed = err
		http.Error(w, err.Error(), http.StatusGone)
		return
	}
	t.next++
	t.complete = r.Header.Get("Fc-Last") == "1"
	w.WriteHeader(http.StatusNoContent)
}

// getChunk serves chunk seq of a download: the current one again (a retry),
// or the next one, waiting for it up to chunkWait.
func (h *Hub) getChunk(w http.ResponseWriter, r *http.Request, node string) {
	t := h.transferOf(node, r.PathValue("id"), false)
	seq, ok := chunkSeq(r)
	if t == nil || !ok {
		http.Error(w, "no such transfer", http.StatusGone)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case seq == t.next && seq > 0:
	case seq == t.next+1:
		timer := time.NewTimer(chunkWait)
		defer timer.Stop()
		select {
		case c := <-t.chunks:
			if c.err != nil {
				t.failed = c.err
			}
			t.cur, t.next = c, seq
		case <-timer.C:
			w.WriteHeader(http.StatusAccepted)
			return
		case <-r.Context().Done():
			return
		}
	default:
		http.Error(w, fmt.Sprintf("expected chunk %d", t.next+1), http.StatusConflict)
		return
	}
	if t.failed != nil {
		http.Error(w, "the old server's export failed: "+t.failed.Error(), http.StatusGone)
		return
	}
	if t.cur.last {
		w.Header().Set("Fc-Last", "1")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(t.cur.data) //nolint:errcheck
}

// Agent side.

// streamOps run with a transfer: an upload (the Runtime writes) or a
// download (the Runtime reads).
var streamOps = map[string]bool{opExportVolume: true, opDumpDB: true, opImportVolume: true, opRestoreDB: true}

// executeStream runs a streaming operation, moving its data through the
// control plane's transfer a.Transfer.
func (a *Agent) executeStream(ctx context.Context, op string, ar args) error {
	if ar.Transfer == "" {
		return fmt.Errorf("%s: no transfer", op)
	}
	switch op {
	case opExportVolume:
		return a.uploadTo(ctx, ar.Transfer, func(w io.Writer) error { return a.Runtime.ExportVolume(ctx, ar.App, w) })
	case opDumpDB:
		return a.uploadTo(ctx, ar.Transfer, func(w io.Writer) error { return a.Runtime.DumpDB(ctx, ar.AppID, w) })
	case opImportVolume:
		return a.downloadFrom(ctx, ar.Transfer, func(r io.Reader) error { return a.Runtime.ImportVolume(ctx, ar.App, r) })
	case opRestoreDB:
		return a.downloadFrom(ctx, ar.Transfer, func(r io.Reader) error { return a.Runtime.RestoreDB(ctx, ar.AppID, r) })
	}
	return fmt.Errorf("unknown streaming operation %q", op)
}

func (a *Agent) uploadTo(ctx context.Context, id string, produce func(io.Writer) error) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := produce(pw)
		pw.CloseWithError(err)
		done <- err
	}()
	err := func() error {
		for seq := 1; ; seq++ {
			buf := make([]byte, ChunkSize)
			n, rerr := io.ReadFull(pr, buf)
			last := errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF)
			if rerr != nil && !last {
				return rerr
			}
			if err := a.sendChunk(ctx, id, seq, buf[:n], last); err != nil {
				return err
			}
			if last {
				return nil
			}
		}
	}()
	pr.CloseWithError(err) // stops the producer when sending failed
	if perr := <-done; perr != nil {
		return perr
	}
	return err
}

// transferRequest sends one chunk request, retried on network errors and
// 5xx answers (a blip, a control-plane restart is fatal anyway: 410).
func (a *Agent) transferRequest(ctx context.Context, method, path string, body []byte, last bool) (*http.Response, error) {
	backoff := time.Second
	for attempt := 0; ; attempt++ {
		rctx, cancel := context.WithTimeout(ctx, 55*time.Second)
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(rctx, method, strings.TrimSuffix(a.URL, "/")+path, rd)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+a.Token)
		if last {
			req.Header.Set("Fc-Last", "1")
		}
		c := a.HTTP
		if c == nil {
			c = http.DefaultClient
		}
		resp, err := c.Do(req)
		if err == nil && resp.StatusCode < 500 {
			// The body is read before the request's deadline ends.
			b, rerr := io.ReadAll(io.LimitReader(resp.Body, ChunkSize+1))
			resp.Body.Close()
			cancel()
			if rerr == nil {
				resp.Body = io.NopCloser(bytes.NewReader(b))
				return resp, nil
			}
			err = rerr
		} else {
			if err == nil {
				msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
				resp.Body.Close()
				err = fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
			}
			cancel()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt >= 8 {
			return nil, fmt.Errorf("transfer: %w", err)
		}
		a.Log.Warn("transfer chunk failed, retrying", "path", path, "in", backoff, "err", err)
		sleep(ctx, backoff)
		backoff = min(backoff*2, 20*time.Second)
	}
}

func refusal(resp *http.Response) error {
	msg, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusGone {
		if s := strings.TrimSpace(string(msg)); s != "" && s != "no such transfer" {
			return errors.New(s)
		}
		return errTransferGone
	}
	return fmt.Errorf("transfer: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
}

func (a *Agent) sendChunk(ctx context.Context, id string, seq int, data []byte, last bool) error {
	resp, err := a.transferRequest(ctx, http.MethodPut, fmt.Sprintf("/v1/transfers/%s/%d", id, seq), data, last)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent {
		return refusal(resp)
	}
	return nil
}

func (a *Agent) downloadFrom(ctx context.Context, id string, consume func(io.Reader) error) error {
	pr, pw := io.Pipe()
	go func() {
		for seq := 1; ; {
			resp, err := a.transferRequest(ctx, http.MethodGet, fmt.Sprintf("/v1/transfers/%s/%d", id, seq), nil, false)
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			switch resp.StatusCode {
			case http.StatusAccepted: // not ready yet
				continue
			case http.StatusOK:
			default:
				pw.CloseWithError(refusal(resp))
				return
			}
			b, _ := io.ReadAll(resp.Body)
			if _, err := pw.Write(b); err != nil {
				return // the consumer stopped
			}
			if resp.Header.Get("Fc-Last") == "1" {
				pw.Close()
				return
			}
			seq++
		}
	}()
	err := consume(pr)
	pr.CloseWithError(errors.Join(err, io.ErrClosedPipe))
	return err
}
