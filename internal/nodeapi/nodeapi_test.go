// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/repo"
)

// fake implements the operations the tests use; the others panic.
type fake struct {
	node.Runtime
	mu      sync.Mutex
	stopped []string
	limits  plans.Plan
}

func (f *fake) Stop(_ context.Context, app string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if app == "broken" {
		return errors.New("no such container")
	}
	f.stopped = append(f.stopped, app)
	return nil
}

func (f *fake) Start(_ context.Context, app string) (bool, error) { return app == "has-one", nil }

func (f *fake) ApplyLimits(_ context.Context, _ string, p plans.Plan) error {
	f.limits = p
	return nil
}

func (f *fake) Build(_ context.Context, s builder.Spec, log io.Writer) (string, string, error) {
	for i := range 3 {
		fmt.Fprintf(log, "step %d of %s\n", i, s.AppName)
		time.Sleep(30 * time.Millisecond)
	}
	return "fodycloud/app-" + s.AppName + ":7", "abc123", nil
}

// Deploy blocks until cancelled, except for the app "swap", which replaces
// deployment 6 at once.
func (f *fake) Deploy(ctx context.Context, s deployer.Spec, log io.Writer) ([]deployer.Replaced, error) {
	fmt.Fprintln(log, "starting")
	if s.AppName == "swap" {
		return []deployer.Replaced{{DeploymentID: 6, Log: "old version's last line\n"}}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func setup(t *testing.T, rt node.Runtime, token string, opts ...func(*Agent)) (*Hub, context.CancelFunc) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var seenMu sync.Mutex
	seen := map[string]string{}
	h := &Hub{Log: log, PollWait: 200 * time.Millisecond, PickupTimeout: 2 * time.Second,
		Auth: func(_ context.Context, tok string) (string, error) {
			if tok == "fcn_good" {
				return "cm-1", nil
			}
			return "", errors.New("unknown token")
		},
		Seen: func(_ context.Context, node, version string) {
			seenMu.Lock()
			seen[node] = version
			seenMu.Unlock()
		},
	}
	srv := httptest.NewServer(h.Handler())
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{URL: srv.URL, Token: token, Version: "v-test", Runtime: rt, Log: log, FlushEvery: 20 * time.Millisecond}
	for _, o := range opts {
		o(a)
	}
	go a.Run(ctx)
	t.Cleanup(func() { cancel(); srv.Close() })
	return h, cancel
}

func TestRemoteOperations(t *testing.T) {
	f := &fake{}
	h, _ := setup(t, f, "fcn_good")
	rt := h.Runtime("cm-1")
	ctx := context.Background()

	if err := rt.Stop(ctx, "blog"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := rt.Stop(ctx, "broken"); err == nil || err.Error() != "no such container" {
		t.Errorf("Stop(broken) = %v, want the node's error", err)
	}
	if ok, err := rt.Start(ctx, "has-one"); !ok || err != nil {
		t.Errorf("Start = %v, %v", ok, err)
	}
	if err := rt.ApplyLimits(ctx, "blog", plans.Plan{CPUs: 0.5, Memory: "256m"}); err != nil || f.limits.Memory != "256m" {
		t.Errorf("ApplyLimits: %v, %+v", err, f.limits)
	}

	var log strings.Builder
	img, commit, err := rt.Build(ctx, builder.Spec{AppName: "blog", Repo: repo.Repo{CloneURL: "https://x/y.git"}}, &log)
	if err != nil || img != "fodycloud/app-blog:7" || commit != "abc123" {
		t.Fatalf("Build = %q, %q, %v", img, commit, err)
	}
	if want := "step 0 of blog\nstep 1 of blog\nstep 2 of blog\n"; log.String() != want {
		t.Errorf("build output = %q, want %q", log.String(), want)
	}
}

func TestCancelReachesTheAgent(t *testing.T) {
	h, _ := setup(t, &fake{}, "fcn_good")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := h.Runtime("cm-1").Deploy(ctx, deployer.Spec{AppName: "blog"}, io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Deploy = %v, want the caller's deadline", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("the caller waited past its deadline")
	}
}

// The versions a node's deploy replaced come back to the control plane,
// which saves their output.
func TestDeployReturnsTheReplacedVersions(t *testing.T) {
	h, _ := setup(t, &fake{}, "fcn_good")
	got, err := h.Runtime("cm-1").Deploy(context.Background(), deployer.Spec{AppName: "swap"}, io.Discard)
	if err != nil || len(got) != 1 || got[0].DeploymentID != 6 || got[0].Log != "old version's last line\n" {
		t.Fatalf("Deploy = %+v, %v; want deployment 6 with its line", got, err)
	}
}

func TestOfflineNodeIsUnreachable(t *testing.T) {
	h, _ := setup(t, &fake{}, "fcn_bad") // the agent can't authenticate
	err := h.Runtime("cm-1").Stop(context.Background(), "blog")
	if !errors.Is(err, node.ErrUnreachable) {
		t.Fatalf("Stop = %v, want ErrUnreachable", err)
	}
	// Positive control: a working agent takes the same operation.
	h2, _ := setup(t, &fake{}, "fcn_good")
	if err := h2.Runtime("cm-1").Stop(context.Background(), "blog"); err != nil {
		t.Fatalf("Stop with a working agent: %v", err)
	}
}

func TestOtherNodesQueueIsNotServed(t *testing.T) {
	h, _ := setup(t, &fake{}, "fcn_good") // the agent is cm-1
	err := h.Runtime("et-1").Stop(context.Background(), "blog")
	if !errors.Is(err, node.ErrUnreachable) {
		t.Fatalf("an operation for et-1 must not run on cm-1: %v", err)
	}
}

func TestOrphanedOperationsAreCancelled(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Hub{Log: log, PollWait: 100 * time.Millisecond,
		Auth: func(context.Context, string) (string, error) { return "cm-1", nil }}
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	body := strings.NewReader(`{"version":"v","running":["from-before-the-restart"]}`)
	req := httptest.NewRequest("POST", "/v1/poll", body)
	req.Header.Set("Authorization", "Bearer fcn_x")
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"cancel":["from-before-the-restart"]`) {
		t.Fatalf("poll = %s, want the orphaned operation cancelled", rec.Body.String())
	}
}

// hang is a node whose deploys never end, even when cancelled: its agent
// died in the middle.
type hang struct {
	node.Runtime
	started chan struct{}
}

func (h *hang) Deploy(context.Context, deployer.Spec, io.Writer) ([]deployer.Replaced, error) {
	close(h.started)
	select {}
}

// An operation whose agent stops polling fails as unreachable, instead of
// waiting for a result that won't come.
func TestSilentAgentFailsItsOperations(t *testing.T) {
	rt := &hang{started: make(chan struct{})}
	h, stopAgent := setup(t, rt, "fcn_good")
	h.SilentTimeout = 400 * time.Millisecond
	go func() { <-rt.started; stopAgent() }()
	start := time.Now()
	_, err := h.Runtime("cm-1").Deploy(context.Background(), deployer.Spec{AppName: "blog"}, io.Discard)
	if !errors.Is(err, node.ErrUnreachable) || !strings.Contains(err.Error(), "stopped answering") {
		t.Fatalf("Deploy on a dead agent = %v, want unreachable", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s to notice", d)
	}
}

// A full agent keeps polling: operations waiting for a slot, and the ones
// running, aren't taken for lost however long the running ones take.
func TestFullAgentKeepsPolling(t *testing.T) {
	h, _ := setup(t, &fake{}, "fcn_good", func(a *Agent) { a.maxRunning = 1 })
	h.SilentTimeout = 400 * time.Millisecond
	rt := h.Runtime("cm-1")
	deploy := func(app string, d time.Duration) <-chan error {
		done := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), d)
			defer cancel()
			_, err := rt.Deploy(ctx, deployer.Spec{AppName: app}, io.Discard) // the fake's runs until cancelled
			done <- err
		}()
		return done
	}
	first := deploy("first", 1500*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	second := deploy("second", 2500*time.Millisecond) // waits for the slot, then runs
	for name, done := range map[string]<-chan error{"running": first, "waiting, then running": second} {
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the %s operation = %v, want its caller's deadline (not lost)", name, err)
		}
	}
}
