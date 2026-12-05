// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fodydev/fodycloud/internal/health"
	"github.com/fodydev/fodycloud/internal/node"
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
	// MaxRunning bounds concurrent operations (default 16); more wait for
	// a slot while the agent keeps polling, reporting them as running.
	MaxRunning int
	// FlushEvery is how often output is sent (default 1 s).
	FlushEvery time.Duration
	// ZoneFile, when set, is kept up to date with the apps' DNS records
	// (this server's apps DNS reads it).
	ZoneFile string
	// PingHost is this node's latency probe (<node>.ping.apps.<domain>),
	// answered by WakeHandler for PingOrigin (the dashboard); "" = none.
	PingHost, PingOrigin string
	// Health configures the server's health report, sent every minute
	// (status.go).
	Health health.Config
	// StatusHost serves this node's copy of the status page
	// (<node>.status.apps.<domain>), kept in StatusFile; "" = none. Region
	// is the node's region, named in the page's banner.
	StatusHost, StatusFile, Region string

	mu       sync.Mutex
	running  map[string]context.CancelFunc
	snapshot atomic.Pointer[statuspage.Snapshot]
}

// Run serves the control plane until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) {
	a.running = map[string]context.CancelFunc{}
	n := a.MaxRunning
	if n <= 0 {
		n = 16
	}
	slots := make(chan struct{}, n)
	if a.ZoneFile != "" {
		go a.syncZone(ctx)
	}
	go a.reportHealth(ctx)
	if a.StatusHost != "" && a.StatusFile != "" {
		go a.syncStatus(ctx)
	}
	backoff := time.Second
	for ctx.Err() == nil {
		resp, err := a.poll(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.Log.Warn("control plane unreachable, retrying", "in", backoff, "err", err)
			sleep(ctx, backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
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
	pctx, cancel := context.WithTimeout(ctx, 45*time.Second) // the control plane answers within 25 s
	defer cancel()
	resp, err := a.post(pctx, "/v1/poll", "application/json", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("poll: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out PollResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("poll: %w", err)
	}
	return &out, nil
}

func (a *Agent) post(ctx context.Context, path, ctype string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(a.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	req.Header.Set("Content-Type", ctype)
	c := a.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	return c.Do(req)
}

// execute runs one command and reports it. Output is buffered and sent every
// FlushEvery; the result is sent after the last output, with retries (a
// build that took ten minutes must not be lost to a network blip).
func (a *Agent) execute(ctx context.Context, cmd Command) {
	out := &outbox{a: a, id: cmd.ID, cancelCmd: a.cancelOf(cmd.ID)}
	stop := out.start(ctx, or(a.FlushEvery, time.Second))
	var v any
	var err error
	if streamOps[cmd.Op] {
		var ar args
		if err = json.Unmarshal(cmd.Args, &ar); err == nil {
			err = a.executeStream(ctx, cmd.Op, ar)
		}
	} else {
		v, err = Execute(ctx, a.Runtime, cmd.Op, cmd.Args, out)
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
// failures and control-plane restarts for about ten minutes.
func (a *Agent) sendResult(cmd Command, res Result) {
	body, _ := json.Marshal(res)
	backoff := time.Second
	for attempt := 0; ; attempt++ {
		// The result is sent even if the command was cancelled meanwhile:
		// the control plane ignores it then (410).
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		resp, perr := a.post(rctx, "/v1/commands/"+cmd.ID+"/result", "application/json", body)
		if perr == nil {
			resp.Body.Close()
			cancel()
			if resp.StatusCode < 500 {
				return
			}
			perr = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else {
			cancel()
		}
		if attempt >= 20 {
			a.Log.Error("result lost", "op", cmd.Op, "id", cmd.ID, "err", perr)
			return
		}
		time.Sleep(backoff)
		backoff = min(backoff*2, 30*time.Second)
	}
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
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		resp, err := o.a.post(ctx, "/v1/commands/"+o.id+"/output", "text/plain; charset=utf-8", chunk)
		cancel()
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusGone { // the caller gave up
				o.cancelCmd()
				return
			}
			if resp.StatusCode < 500 {
				return
			}
		}
		time.Sleep(time.Second)
	}
	o.a.Log.Warn("output lost", "id", o.id, "bytes", len(chunk))
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
