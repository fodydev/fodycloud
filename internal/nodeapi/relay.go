// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

// The admin CLI (`fodycloud admin …`, run with `docker compose exec` in the
// control plane's container) is a process of its own, and no agent polls
// its hub. It sends its operations on other servers' apps (a plan's limits,
// a suspension's stops) to the running control plane instead, over a Unix
// socket that only that container sees: the same trust as the database
// password and the Docker socket the CLI already holds.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fodydev/fodycloud/internal/node"
)

// RelaySocket is where the control plane takes the CLI's operations.
const RelaySocket = "/run/fodycloud/relay.sock"

type relayCall struct {
	Node string          `json:"node"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args"`
}

type relayResult struct {
	Result
	Output      string `json:"output,omitempty"`
	Unreachable bool   `json:"unreachable,omitempty"` // the error is node.ErrUnreachable
}

// relayedError is an operation's error as the control plane gave it,
// still matching node.ErrUnreachable when it was one.
type relayedError struct {
	msg         string
	unreachable bool
}

func (e relayedError) Error() string        { return e.msg }
func (e relayedError) Is(target error) bool { return e.unreachable && target == node.ErrUnreachable }

// ServeRelay takes the CLI's operations on the Unix socket at path until
// ctx ends.
func (h *Hub) ServeRelay(ctx context.Context, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) { // the last run's
		return err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return err
	}
	srv := &http.Server{Handler: http.HandlerFunc(h.relay), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close() //nolint:errcheck
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// lockedBuffer collects an operation's output, which the agent's requests
// write while the relay waits.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (h *Hub) relay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/call" {
		http.NotFound(w, r)
		return
	}
	var c relayCall
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&c); err != nil || c.Node == "" || c.Op == "" {
		http.Error(w, "bad call", http.StatusBadRequest)
		return
	}
	var out lockedBuffer
	var res relayResult
	err := h.send(r.Context(), c.Node, c.Op, c.Args, &out, &res.Value)
	res.Output = out.String()
	if err != nil {
		res.Error, res.Unreachable = err.Error(), errors.Is(err, node.ErrUnreachable)
	}
	writeJSON(w, res)
}

// relayed sends an operation to the control plane at h.Relay (the CLI's
// side of the relay).
func (h *Hub) relayed(ctx context.Context, name, op string, args json.RawMessage, out io.Writer, res any) error {
	body, err := json.Marshal(relayCall{Node: name, Op: op, Args: args})
	if err != nil {
		return err
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", h.Relay)
		}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://relay/call", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: only the running control plane reaches node %s's agent, and it isn't answering (%v): start it, then retry",
			node.ErrUnreachable, name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s on %s: the control plane answered %s", op, name, resp.Status)
	}
	var rr relayResult
	if err := json.NewDecoder(resp.Body).Decode(&rr); err != nil {
		return fmt.Errorf("%s on %s: bad answer from the control plane: %w", op, name, err)
	}
	if out != nil && rr.Output != "" {
		io.WriteString(out, rr.Output) //nolint:errcheck
	}
	err = decodeResult(op, name, Result{Value: rr.Value}, res)
	if rr.Error != "" {
		return relayedError{msg: rr.Error, unreachable: rr.Unreachable}
	}
	return err
}
