// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"cmp"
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
	"github.com/fodydev/fodycloud/internal/reqlog"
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
	// Wakeable lists the apps a node's agent may wake by itself while the
	// control plane is unreachable (host → app), and Woken records those it
	// woke (wake.go; nil: not served).
	Wakeable func(ctx context.Context, node string) (map[string]string, error)
	Woken    func(ctx context.Context, node string, apps []string) error
	// Health stores an agent's health report (nil: POST /v1/health isn't
	// served).
	Health func(ctx context.Context, node string, r health.Report) error
	// Status is the status page's snapshot, for the agents' copies (nil:
	// GET /v1/status isn't served).
	Status func() *statuspage.Snapshot
	// Notify emails the admins an agent's alert (nil: POST /v1/notify isn't
	// served; see notify.go).
	Notify func(ctx context.Context, subject, body string)
	// TLS renders a node's Traefik file of the apps' custom domains and
	// certificates (service.ServerTLS; nil: GET /v1/tls isn't served).
	TLS func(ctx context.Context, node, wakeService string) ([]byte, string, error)
	// Relay, in the admin CLI, is the control plane's socket (RelaySocket):
	// operations go there instead of a queue no agent polls (relay.go).
	Relay string
	Log   *slog.Logger

	// Timing; zero means the default below (tests shorten them).
	PollWait, PickupTimeout, SilentTimeout time.Duration

	mu        sync.Mutex
	nodes     map[string]*queue
	transfers map[string]*transfer
	polled    map[string]time.Time // each node's last poll
	zones     zoneCopies           // what each agent's copy of the zone holds (dns.go)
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

// The hub's timing.
const (
	// defaultPollWait is how long a poll waits for work: under Traefik's
	// 60 s write timeout, and the agent's pollTimeout.
	defaultPollWait = 25 * time.Second
	// defaultPickupTimeout is how long a command waits for its agent to
	// take it before the node counts as unreachable.
	defaultPickupTimeout = 30 * time.Second
	// defaultSilentTimeout fails an operation an agent took when the agent
	// stops polling for that long (it polls at least every PollWait): it
	// died or lost the network, so the result won't come.
	defaultSilentTimeout = 2 * time.Minute
	// shortOpTimeout bounds the operations not in longOps whose caller set
	// no deadline.
	shortOpTimeout = 2 * time.Minute
	// lostAfter is how long a taken command may be missing from its
	// agent's running list before it counts as lost.
	lostAfter = 10 * time.Second
)

func newID() string {
	b := make([]byte, 12)
	rand.Read(b) //nolint:errcheck // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// call sends an operation to a node and waits for its result, decoded into
// res (when not nil). Output goes to out (nil = discarded).
func (h *Hub) call(ctx context.Context, name, op string, a args, out io.Writer, res any) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if h.Relay != "" {
		return h.relayed(ctx, name, op, raw, out, res)
	}
	return h.send(ctx, name, op, raw, out, res)
}

// send queues an operation (its arguments marshalled) for a node's agent
// and waits for its result.
func (h *Hub) send(ctx context.Context, name, op string, raw json.RawMessage, out io.Writer, res any) (err error) {
	if _, ok := ctx.Deadline(); !ok && !longOps[op] {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, shortOpTimeout)
		defer cancel()
	}
	q, c := h.enqueue(name, Command{ID: newID(), Op: op, Args: raw}, out)
	start := time.Now()
	defer func() {
		if err != nil {
			h.log().Warn("operation on a server failed", "node", name, "op", op, "command", c.cmd.ID,
				"duration_ms", time.Since(start).Milliseconds(), "request_id", reqlog.ID(ctx), "err", err)
		}
	}()
	pickupTimeout := cmp.Or(h.PickupTimeout, defaultPickupTimeout)
	pickup := time.NewTimer(pickupTimeout)
	defer pickup.Stop()
	silent := cmp.Or(h.SilentTimeout, defaultSilentTimeout)
	alive := time.NewTicker(min(silent/4, 15*time.Second))
	defer alive.Stop()
	for {
		select {
		case r := <-c.done:
			return decodeResult(op, name, r, res)
		case <-pickup.C:
			if h.dropIf(q, c, func() bool { return c.takenAt.IsZero() }) {
				return fmt.Errorf("%w: node %s didn't take the operation within %s (its agent is offline or can't reach the control plane)",
					node.ErrUnreachable, name, pickupTimeout)
			}
		case <-alive.C:
			if h.dropIf(q, c, func() bool {
				return !c.takenAt.IsZero() && time.Since(c.takenAt) > silent && time.Since(h.polled[name]) > silent
			}) {
				return fmt.Errorf("%w: the agent of node %s stopped answering during the operation", node.ErrUnreachable, name)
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

// enqueue queues a command for a node's agent.
func (h *Hub) enqueue(name string, cmd Command, out io.Writer) (*queue, *call) {
	c := &call{cmd: cmd, node: name, out: out, done: make(chan Result, 1)}
	h.mu.Lock()
	defer h.mu.Unlock()
	q := h.queue(name)
	q.pending = append(q.pending, c)
	q.calls[cmd.ID] = c
	q.signal()
	return q, c
}

// dropIf forgets c if lost reports it lost (evaluated with h.mu held).
func (h *Hub) dropIf(q *queue, c *call, lost func() bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !lost() {
		return false
	}
	h.forget(q, c)
	return true
}

// decodeResult is a call's outcome: its error, or its value decoded into
// res.
func decodeResult(op, name string, r Result, res any) error {
	if len(r.Value) > 0 && res != nil {
		if err := json.Unmarshal(r.Value, res); err != nil && r.Error == "" {
			return fmt.Errorf("%s on %s: bad result: %w", op, name, err)
		}
	}
	if r.Error != "" {
		return errors.New(r.Error)
	}
	return nil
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
//	GET  /v1/wakeable              the apps the agent may wake while this is down (see wake.go)
//	POST /v1/woken                 the apps it woke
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
	if h.Wakeable != nil && h.Woken != nil {
		mux.HandleFunc("GET /v1/wakeable", h.auth(h.wakeable))
		mux.HandleFunc("POST /v1/woken", h.auth(h.woken))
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
	if h.TLS != nil {
		mux.HandleFunc("GET /v1/tls", h.auth(h.tls))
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
	// Commands the agent took but no longer runs, without a result (it
	// reports them until their result is posted): it restarted in between,
	// or gave up posting the result.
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

	timer := time.NewTimer(cmp.Or(h.PollWait, defaultPollWait))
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

// serveWithETag answers v as JSON, or 304 Not Modified when the agent's
// copy already has etag.
func serveWithETag(w http.ResponseWriter, r *http.Request, etag string, v any) {
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, v)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}

func (h *Hub) log() *slog.Logger {
	if h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}
