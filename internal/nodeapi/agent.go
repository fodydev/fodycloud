// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/statuspage"
)

// Agent runs on a node: it long-polls the control plane for operations, runs
// them on the node's Runtime, and posts their output and result. It keeps
// running through network failures and control-plane restarts, retrying
// with a backoff; operations already running finish meanwhile.
type Agent struct {
	URL     string // the control plane's node API, e.g. https://nodes.fodycloud.example
	Token   string // this node's token (fcn_…)
	Version string
	Runtime node.Runtime
	HTTP    *http.Client // its TLS settings trust the control plane's certificate
	Log     *slog.Logger
	// maxRunning bounds concurrent operations (defaultMaxRunning); more
	// wait for a slot while the agent keeps polling, reporting them as
	// running.
	maxRunning int
	// FlushEvery is how often output is sent (default 1 s).
	FlushEvery time.Duration
	// ZoneFile, when set, is kept up to date with the apps' DNS records
	// (this server's apps DNS reads it).
	ZoneFile string
	// PingHost is this node's latency probe (<node>.ping.apps.<domain>),
	// answered by WakeHandler for PingOrigin (the dashboard); "" = none.
	PingHost, PingOrigin string
	// Health configures the server's health report, sent every
	// health.Every (status.go).
	Health health.Config
	// StatusHost serves this node's copy of the status page
	// (<node>.status.apps.<domain>), kept in StatusFile; "" = none. Region
	// is the node's region, named in the page's banner.
	StatusHost, StatusFile, Region string
	// TraefikDir, when set, gets the server's Traefik file of the apps'
	// custom domains and certificates (tls.go).
	TraefikDir string

	mu      sync.Mutex
	running map[string]context.CancelFunc
	// Waking apps while the control plane is down (wake.go): this node's
	// sleeping apps by host, the apps woken but not yet reported, and their
	// hosts.
	wakeable  map[string]string
	woken     []string
	wokeHosts map[string]string
	snapshot  atomic.Pointer[statuspage.Snapshot]
}

// Defaults of the agent.
const (
	defaultMaxRunning = 16
	// The agent retries a failed poll after pollRetryFirst, doubling up to
	// pollRetryMost while the control plane can't be reached.
	pollRetryFirst = time.Second
	pollRetryMost  = 30 * time.Second
)

// Run serves the control plane until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) {
	a.running = map[string]context.CancelFunc{}
	slots := make(chan struct{}, cmp.Or(a.maxRunning, defaultMaxRunning))
	if a.ZoneFile != "" {
		go a.syncZone(ctx)
	}
	go a.reportHealth(ctx)
	go a.syncWakes(ctx)
	if a.TraefikDir != "" {
		go a.syncTLS(ctx)
	}
	if a.StatusHost != "" && a.StatusFile != "" {
		go a.syncStatus(ctx)
	}
	backoff := pollRetryFirst
	for ctx.Err() == nil {
		resp, err := a.poll(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.Log.Warn("control plane unreachable, retrying", "in", backoff, "err", err)
			periodic.Sleep(ctx, backoff)
			backoff = min(backoff*2, pollRetryMost)
			continue
		}
		backoff = pollRetryFirst
		a.mu.Lock()
		for _, id := range resp.Cancel {
			if cancel, ok := a.running[id]; ok {
				cancel()
			}
		}
		a.mu.Unlock()
		// Never wait here for a slot: the hub counts the operations of an
		// agent that stops polling as lost.
		for _, cmd := range resp.Commands {
			cctx, cancel := context.WithCancel(ctx)
			a.mu.Lock()
			a.running[cmd.ID] = cancel
			a.mu.Unlock()
			go func() {
				defer a.finished(cmd.ID)
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
					a.execute(cctx, cmd)
				case <-cctx.Done():
					a.sendResult(cmd, Result{Error: "cancelled before it started"})
				}
			}()
		}
	}
}

func (a *Agent) finished(id string) {
	a.mu.Lock()
	if cancel, ok := a.running[id]; ok {
		cancel()
		delete(a.running, id)
	}
	a.mu.Unlock()
}

func (a *Agent) poll(ctx context.Context) (*PollResponse, error) {
	a.mu.Lock()
	req := PollRequest{Version: a.Version, Running: make([]string, 0, len(a.running))}
	for id := range a.running {
		req.Running = append(req.Running, id)
	}
	a.mu.Unlock()
	body, _ := json.Marshal(req)
	pctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	resp, err := a.post(pctx, "/v1/poll", "application/json", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, httpError("poll", resp)
	}
	var out PollResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("poll: %w", err)
	}
	return &out, nil
}

// execute runs one command and reports it. Output is buffered and sent every
// FlushEvery; the result is sent after the last output, with retries (a
// build that took ten minutes must not be lost to a network blip).
func (a *Agent) execute(ctx context.Context, cmd Command) {
	out := &outbox{a: a, id: cmd.ID, cancelCmd: a.cancelOf(cmd.ID)}
	stop := out.start(ctx, cmp.Or(a.FlushEvery, time.Second))
	var v any
	var err error
	if streamOps[cmd.Op] {
		var ar args
		if err = json.Unmarshal(cmd.Args, &ar); err == nil {
			err = a.executeStream(ctx, cmd.Op, ar)
		}
	} else {
		v, err = execute(ctx, a.Runtime, cmd.Op, cmd.Args, out)
	}
	stop()
	var res Result
	if v != nil {
		if b, merr := json.Marshal(v); merr == nil {
			res.Value = b
		} else if err == nil {
			err = merr
		}
	}
	if err != nil {
		res.Error = err.Error()
	}
	a.sendResult(cmd, res)
}

// sendResult posts an operation's result, retrying through network
// failures and control-plane restarts for about ten minutes. It's sent even
// if the command was cancelled meanwhile: the control plane ignores it then
// (410).
func (a *Agent) sendResult(cmd Command, res Result) {
	body, _ := json.Marshal(res)
	err := periodic.Retry(context.Background(), 21, time.Second, 30*time.Second, func() error {
		return a.postOnce(context.Background(), "/v1/commands/"+cmd.ID+"/result", "application/json", body, nil)
	})
	if err != nil {
		a.Log.Error("result lost", "op", cmd.Op, "id", cmd.ID, "err", err)
	}
}

// postOnce posts body once: an error for a network failure or a 5xx answer
// (worth retrying). onAnswer, if set, sees the other answers.
func (a *Agent) postOnce(ctx context.Context, path, ctype string, body []byte, onAnswer func(status int)) error {
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := a.post(rctx, path, ctype, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return httpError(path, resp)
	}
	if onAnswer != nil {
		onAnswer(resp.StatusCode)
	}
	return nil
}

func (a *Agent) cancelOf(id string) func() {
	return func() {
		a.mu.Lock()
		if cancel, ok := a.running[id]; ok {
			cancel()
		}
		a.mu.Unlock()
	}
}

// outbox buffers a command's output and sends it periodically.
type outbox struct {
	a         *Agent
	id        string
	cancelCmd func()
	mu        sync.Mutex
	buf       bytes.Buffer
}

func (o *outbox) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

// start sends the output every interval; the returned function sends what is
// left and stops.
func (o *outbox) start(ctx context.Context, every time.Duration) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				o.flush()
			case <-done:
				o.flush()
				return
			}
		}
	}()
	return func() { close(done); wg.Wait() }
}

func (o *outbox) flush() {
	o.mu.Lock()
	chunk := append([]byte(nil), o.buf.Bytes()...)
	o.buf.Reset()
	o.mu.Unlock()
	if len(chunk) == 0 {
		return
	}
	err := periodic.Retry(context.Background(), 3, time.Second, time.Second, func() error {
		return o.a.postOnce(context.Background(), "/v1/commands/"+o.id+"/output", "text/plain; charset=utf-8", chunk, func(status int) {
			if status == http.StatusGone { // the caller gave up
				o.cancelCmd()
			}
		})
	})
	if err != nil {
		o.a.Log.Warn("output lost", "id", o.id, "bytes", len(chunk), "err", err)
	}
}
