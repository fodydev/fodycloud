// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/ratelimit"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// Hub queues operations for the agents of remote nodes and serves the
// agents' API. Queues live in memory: the control plane is one process, and
// a caller waiting for a result is gone after a restart anyway.
type Hub struct {
	// Auth maps an agent's bearer token to its node name.
	Auth func(ctx context.Context, token string) (string, error)
	// Seen records an agent's poll (its heartbeat).
	Seen func(ctx context.Context, node, version string)
	// Zone returns the apps' DNS records (app → IP) for the agents' copies
	// (nil: no apps DNS, GET /v1/zone isn't served).
	Zone func(ctx context.Context) (map[string]string, error)
	// Wake serves the app hosts' visitors that agents forward (nil: not
	// served).
	Wake http.Handler
	// Health stores an agent's health report (nil: POST /v1/health isn't
	// served).
	Health func(ctx context.Context, node string, r health.Report) error
	// Status is the status page's snapshot, for the agents' copies (nil:
	// GET /v1/status isn't served).
	Status func() *statuspage.Snapshot
	// Notify emails the admins an agent's alert (nil: POST /v1/notify isn't
	// served; see notify.go).
	Notify func(ctx context.Context, subject, body string)
	Log    *slog.Logger

	// PollWait is how long a poll waits for work (default 25 s, under
	// Traefik's 60 s write timeout).
	PollWait time.Duration
	// PickupTimeout is how long a command waits for its agent to take it
	// before the node counts as unreachable (default 30 s).
	PickupTimeout time.Duration
	// DefaultTimeout bounds short operations whose caller set no deadline
	// (default 2 min).
	DefaultTimeout time.Duration
	// SilentTimeout fails an operation an agent took when the agent stops
	// polling for that long (default 2 min; it polls at least every
	// PollWait): it died or lost the network, so the result won't come.
	SilentTimeout time.Duration

	mu        sync.Mutex
	nodes     map[string]*queue
	transfers map[string]*transfer
	polled    map[string]time.Time // each node's last poll
	notices   *ratelimit.Limiter   // POST /v1/notify, per node
}

type queue struct {
	pending []*call
	calls   map[string]*call // pending and taken
	cancel  []string
	wake    chan struct{}
}

type call struct {
	cmd     Command
	node    string
	takenAt time.Time // zero while pending
	outMu   sync.Mutex
	out     io.Writer
	done    chan Result // buffered (1)
}

func (h *Hub) queue(node string) *queue {
	if h.nodes == nil {
		h.nodes = map[string]*queue{}
	}
	q, ok := h.nodes[node]
	if !ok {
		q = &queue{calls: map[string]*call{}, wake: make(chan struct{}, 1)}
		h.nodes[node] = q
	}
	return q
}

func (q *queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func newID() string {
	b := make([]byte, 12)
	rand.Read(b) //nolint:errcheck // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// ErrUnreachable means a node's agent didn't take an operation in time.
var ErrUnreachable = node.ErrUnreachable

// call sends an operation to a node and waits for its result, decoded into
// res (when not nil). Output goes to out (nil = discarded).
func (h *Hub) call(ctx context.Context, node, op string, a args, out io.Writer, res any) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if !longOps[op] {
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, or(h.DefaultTimeout, 2*time.Minute))
			defer cancel()
		}
	}
	c := &call{cmd: Command{ID: newID(), Op: op, Args: raw}, node: node, out: out, done: make(chan Result, 1)}
	h.mu.Lock()
	q := h.queue(node)
	q.pending = append(q.pending, c)
	q.calls[c.cmd.ID] = c
	q.signal()
	h.mu.Unlock()

	pickup := time.NewTimer(or(h.PickupTimeout, 30*time.Second))
	defer pickup.Stop()
	silent := or(h.SilentTimeout, 2*time.Minute)
	alive := time.NewTicker(min(silent/4, 15*time.Second))
	defer alive.Stop()
	for {
		select {
		case <-alive.C:
			h.mu.Lock()
			lost := !c.takenAt.IsZero() && time.Since(c.takenAt) > silent && time.Since(h.polled[node]) > silent
			if lost {
				h.forget(q, c)
			}
			h.mu.Unlock()
			if lost {
				return fmt.Errorf("%w: the agent of node %s stopped answering during the operation", ErrUnreachable, node)
			}
		case r := <-c.done:
			if len(r.Value) > 0 && res != nil {
				if err := json.Unmarshal(r.Value, res); err != nil && r.Error == "" {
					return fmt.Errorf("%s on %s: bad result: %w", op, node, err)
				}
			}
			if r.Error != "" {
				return errors.New(r.Error)
			}
			return nil
		case <-pickup.C:
			h.mu.Lock()
			taken := !c.takenAt.IsZero()
			if !taken {
				h.forget(q, c)
			}
			h.mu.Unlock()
			if !taken {
				return fmt.Errorf("%w: node %s didn't take the operation within %s (its agent is offline or can't reach the control plane)",
					ErrUnreachable, node, or(h.PickupTimeout, 30*time.Second))
			}
		case <-ctx.Done():
			h.mu.Lock()
			if !c.takenAt.IsZero() {
				q.cancel = append(q.cancel, c.cmd.ID)
				q.signal()
			}
			h.forget(q, c)
			h.mu.Unlock()
			return ctx.Err()
		}
	}
}

// forget drops a call (h.mu held).
func (h *Hub) forget(q *queue, c *call) {
	delete(q.calls, c.cmd.ID)
	for i, p := range q.pending {
		if p == c {
			q.pending = append(q.pending[:i], q.pending[i+1:]...)
			break
		}
	}
}

// Handler serves the agents' API (on nodes.<domain>):
//
//	POST /v1/poll                  PollRequest → PollResponse (long poll)
//	POST /v1/commands/{id}/output  raw output text
//	POST /v1/commands/{id}/result  Result
//	GET  /v1/zone                  the apps' DNS records (appsdns.Zone, ETag)
//	     /v1/wake/…                a visitor of an app host, forwarded (see dns.go)
//	POST /v1/health                the server's health.Report (see status.go)
//	GET  /v1/status                the status page's snapshot (ETag)
//	POST /v1/notify                an alert for the admins (Notice, see notify.go)
//	PUT  /v1/transfers/{id}/{seq}  a chunk of an app's data, moving (see transfer.go)
//	GET  /v1/transfers/{id}/{seq}
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/poll", h.auth(h.poll))
	mux.HandleFunc("POST /v1/commands/{id}/output", h.auth(h.output))
	mux.HandleFunc("POST /v1/commands/{id}/result", h.auth(h.result))
	if h.Zone != nil {
		mux.HandleFunc("GET /v1/zone", h.auth(h.zone))
	}
	if h.Wake != nil {
		mux.HandleFunc("/v1/wake/", h.auth(h.wake))
	}
	if h.Health != nil {
		mux.HandleFunc("POST /v1/health", h.auth(h.health))
	}
	if h.Status != nil {
		mux.HandleFunc("GET /v1/status", h.auth(h.status))
	}
	if h.Notify != nil {
		mux.HandleFunc("POST /v1/notify", h.auth(h.notify))
	}
	mux.HandleFunc("PUT /v1/transfers/{id}/{seq}", h.auth(h.putChunk))
	mux.HandleFunc("GET /v1/transfers/{id}/{seq}", h.auth(h.getChunk))
	return mux
}

func (h *Hub) auth(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			http.Error(w, "missing node token", http.StatusUnauthorized)
			return
		}
		node, err := h.Auth(r.Context(), tok)
		if err != nil {
			http.Error(w, "invalid node token", http.StatusUnauthorized)
			return
		}
		next(w, r, node)
	}
}

// lostAfter is how long a taken command may be missing from its agent's
// running list before it counts as lost (the agent restarted).
const lostAfter = 10 * time.Second

func (h *Hub) poll(w http.ResponseWriter, r *http.Request, node string) {
	var req PollRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad poll request", http.StatusBadRequest)
		return
	}
	if h.Seen != nil {
		h.Seen(r.Context(), node, req.Version)
	}
	running := map[string]bool{}
	for _, id := range req.Running {
		running[id] = true
	}
	h.mu.Lock()
	if h.polled == nil {
		h.polled = map[string]time.Time{}
	}
	h.polled[node] = time.Now()
	q := h.queue(node)
	// Commands the agent took but no longer runs, without a result: it
	// restarted in between.
	for _, c := range q.calls {
		if !c.takenAt.IsZero() && !running[c.cmd.ID] && time.Since(c.takenAt) > lostAfter {
			c.done <- Result{Error: fmt.Sprintf("the agent of node %s restarted during the operation, or its result was lost", node)}
			h.forget(q, c)
		}
	}
	// Operations nobody waits for any more (the control plane restarted
	// since): stop them, so a deploy of a job marked failed doesn't go live.
	for id := range running {
		if _, ok := q.calls[id]; !ok {
			q.cancel = append(q.cancel, id)
		}
	}
	wake := q.wake
	h.mu.Unlock()

	timer := time.NewTimer(or(h.PollWait, 25*time.Second))
	defer timer.Stop()
	for {
		h.mu.Lock()
		resp := PollResponse{Commands: []Command{}, Cancel: q.cancel}
		for _, c := range q.pending {
			c.takenAt = time.Now()
			resp.Commands = append(resp.Commands, c.cmd)
		}
		q.pending, q.cancel = nil, nil
		h.mu.Unlock()
		if len(resp.Commands) > 0 || len(resp.Cancel) > 0 {
			writeJSON(w, resp)
			return
		}
		select {
		case <-wake:
		case <-timer.C:
			writeJSON(w, resp)
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (h *Hub) lookup(node, id string) *call {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.queue(node).calls[id]
}

func (h *Hub) output(w http.ResponseWriter, r *http.Request, node string) {
	c := h.lookup(node, r.PathValue("id"))
	if c == nil {
		w.WriteHeader(http.StatusGone) // the caller gave up: the agent cancels
		return
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad output", http.StatusBadRequest)
		return
	}
	if c.out != nil && len(b) > 0 {
		c.outMu.Lock()
		c.out.Write(b) //nolint:errcheck
		c.outMu.Unlock()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) result(w http.ResponseWriter, r *http.Request, node string) {
	var res Result
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&res); err != nil {
		http.Error(w, "bad result", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	q := h.queue(node)
	c := q.calls[r.PathValue("id")]
	if c != nil {
		h.forget(q, c)
	}
	h.mu.Unlock()
	if c == nil {
		w.WriteHeader(http.StatusGone)
		return
	}
	c.done <- res
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}
