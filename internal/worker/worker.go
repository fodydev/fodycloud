// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package worker runs the jobs of one server, queued in the deployments
// table: analyses, builds and deploys, restarts and rollbacks, and moves to
// that server. It also runs the control plane's periodic jobs
// (subscriptions, plan reminders, storage limits, heartbeats).
package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/service"
	"github.com/fodydev/fodycloud/internal/stacks"
)

// Worker runs deployments with bounded concurrency.
type Worker struct {
	Svc          *service.Service
	Node         string       // the node whose jobs this worker runs
	Runtime      node.Runtime // that node's operations
	Concurrency  int
	BuildTimeout time.Duration
	// MoveTimeout bounds the copy of a moving app's data (default
	// service.DefaultMoveTimeout), on top of its build.
	MoveTimeout time.Duration
	// DNSSettle: how long a move waits after pointing the app's name to
	// the new server before starting it there (service.DefaultDNSSettle).
	DNSSettle time.Duration
	Log       *slog.Logger
}

// idlePoll is how often an idle worker looks for a job.
const idlePoll = 2 * time.Second

// Run processes jobs until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	w.recoverMoves(ctx)
	go w.RunMoveCleanups(ctx)
	if err := w.Svc.FailInterrupted(ctx, w.Node); err != nil {
		w.Log.Error("recover interrupted jobs", "err", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < max(1, w.Concurrency); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				job, err := w.Svc.ClaimJob(ctx, w.Node)
				if err != nil {
					w.Log.Error("claim job", "err", err)
				}
				if job == nil {
					periodic.Sleep(ctx, idlePoll)
					continue
				}
				w.process(ctx, job)
			}
		}()
	}
	wg.Wait()
}

// RunExpiry checks subscription expiry, plan reminders and storage usage
// (database size limits) every interval.
func (w *Worker) RunExpiry(ctx context.Context, interval time.Duration) {
	periodic.Every(ctx, interval, func(ctx context.Context) {
		if n, err := w.Svc.ExpireSubscriptions(ctx); err != nil {
			w.Log.Error("expire subscriptions", "err", err)
		} else if n > 0 {
			w.Log.Info("subscriptions expired", "count", n)
		}
		if n, err := w.Svc.SendReminders(ctx); err != nil {
			w.Log.Error("plan reminders", "err", err)
		} else if n > 0 {
			w.Log.Info("plan reminders sent", "count", n)
		}
		if err := w.Svc.CheckStorage(ctx); err != nil {
			w.Log.Error("check storage", "err", err)
		}
		if err := w.Svc.PurgeForgeSignups(ctx); err != nil {
			w.Log.Error("purge forge sign-ups", "err", err)
		}
	})
}

// RunHeartbeat records every interval that this node is alive (the
// control plane's own: the agents' polls are theirs).
func (w *Worker) RunHeartbeat(ctx context.Context, version string, interval time.Duration) {
	periodic.Every(ctx, interval, periodic.Logged(w.Log, "node heartbeat", func(ctx context.Context) error {
		return w.Svc.Heartbeat(ctx, w.Node, version)
	}))
}

func (w *Worker) process(ctx context.Context, j *service.Job) {
	log := newLogSink(w.Svc, j.DeploymentID)
	defer log.Close()
	w.Log.Info("deployment started", "app", j.AppName, "deployment", j.DeploymentID, "kind", j.Kind)

	jobCtx, cancel := context.WithTimeout(ctx, w.BuildTimeout+service.DeployTime)
	defer cancel()
	start := time.Now()
	took := func() string { return service.FormatDuration(time.Since(start)) }
	if j.Kind == "detect" {
		w.detect(jobCtx, ctx, j, log)
		return
	}
	if j.Kind == "move" {
		w.move(ctx, j, log)
		return
	}
	err := w.run(jobCtx, j, log)
	if w.Svc.JobCancelled(ctx, j.DeploymentID) {
		w.Log.Info("deployment finished", "app", j.AppName, "deployment", j.DeploymentID, "kind", j.Kind, "outcome", "cancelled")
		return
	}
	if err != nil {
		fmt.Fprintf(log, "\n==> FAILED after %s: %v\n", took(), err)
	} else {
		fmt.Fprintf(log, "\n==> Deployment succeeded in %s\n", took())
	}
	log.Close()
	if ferr := w.Svc.FinishJob(context.WithoutCancel(ctx), j, err); ferr != nil {
		w.Log.Error("finish job", "err", ferr)
	}
	if err == nil { // the previous container is gone: a removed volume can go too
		w.Svc.CleanupStorage(context.WithoutCancel(ctx), j.AppID, j.AppName)
	}
	if err != nil { // often the student's code: Info, with why (the job's log has the rest)
		w.Log.Info("deployment finished", "app", j.AppName, "deployment", j.DeploymentID, "kind", j.Kind, "outcome", "failed", "err", err)
		return
	}
	w.Log.Info("deployment finished", "app", j.AppName, "deployment", j.DeploymentID, "kind", j.Kind, "outcome", "ok")
}

// detect analyses a repository and leaves the result for the student to review.
func (w *Worker) detect(jobCtx, ctx context.Context, j *service.Job, log *logSink) {
	start := time.Now()
	r, err := w.Svc.JobRepo(ctx, j)
	var d stacks.Detection
	if err == nil {
		d, err = w.Runtime.Detect(jobCtx, builder.Spec{AppID: j.AppID, AppName: j.AppName, DeploymentID: j.DeploymentID, Repo: r, Branch: j.Branch, Stack: j.Stack}, log)
	}
	if err == nil {
		fmt.Fprintf(log, "==> Analysis finished in %s\n", service.FormatDuration(time.Since(start)))
	}
	log.Close()
	if w.Svc.JobCancelled(ctx, j.DeploymentID) {
		return
	}
	if ferr := w.Svc.FinishDetect(context.WithoutCancel(ctx), j, d, err); ferr != nil {
		w.Log.Error("finish detect", "err", ferr)
	}
	w.Log.Info("analysis finished", "app", j.AppName, "language", d.Language, "framework", d.Framework, outcome(err))
}

func (w *Worker) run(ctx context.Context, j *service.Job, log *logSink) error {
	image := j.Image
	if image == "" {
		var err error
		if image, err = w.build(ctx, j, "", log); err != nil { // the branch's head
			return err
		}
	} else {
		fmt.Fprintf(log, "==> Reusing image %s (%s)\n", image, j.Kind)
	}
	if w.Svc.JobCancelled(ctx, j.DeploymentID) {
		return errors.New("cancelled")
	}
	if err := w.Svc.SetJobStatus(ctx, j.DeploymentID, "deploying"); err != nil {
		return err
	}
	plan, env, err := w.Svc.JobConfig(ctx, j)
	if err != nil {
		return err
	}
	volume, cache, err := w.Svc.JobStorage(ctx, j, plan)
	if err != nil {
		return err
	}
	deployStart := time.Now()
	replaced, err := w.Runtime.Deploy(ctx, deployer.Spec{
		AppName: j.AppName, UserID: j.UserID, DeploymentID: j.DeploymentID,
		Image: image, Plan: plan, Env: env, HealthPath: j.HealthPath,
		Volume: volume, Cache: cache,
	}, log)
	if err != nil {
		return err
	}
	w.keepReplaced(ctx, j, replaced)
	fmt.Fprintf(log, "==> App started in %s\n", service.FormatDuration(time.Since(deployStart)))
	return nil
}

// keepReplaced saves the last output of the versions a deploy replaced. A
// failure is logged, never the job's: the new version is already live.
func (w *Worker) keepReplaced(ctx context.Context, j *service.Job, replaced []deployer.Replaced) {
	if len(replaced) == 0 {
		return
	}
	if err := w.Svc.SaveRuntimeTails(context.WithoutCancel(ctx), j.AppID, replaced); err != nil {
		w.Log.Error("save the replaced version's output", "app", j.AppName, "deployment", j.DeploymentID, "err", err)
	}
}

// build builds a job's image on this worker's server, within BuildTimeout:
// commit, or the branch's head when "" (j.Commit is the commit the app
// runs, set for every job: only a move rebuilds it). A repository banned
// since the job was queued is refused.
func (w *Worker) build(ctx context.Context, j *service.Job, commit string, log io.Writer) (string, error) {
	r, err := w.Svc.JobRepo(ctx, j)
	if err != nil {
		return "", err
	}
	_, env, err := w.Svc.JobConfig(ctx, j)
	if err != nil {
		return "", err
	}
	buildCtx, cancel := context.WithTimeout(ctx, w.BuildTimeout)
	defer cancel()
	start := time.Now()
	image, built, err := w.Runtime.Build(buildCtx, builder.Spec{
		AppID: j.AppID, AppName: j.AppName, DeploymentID: j.DeploymentID, Repo: r, Branch: j.Branch,
		Commit: commit, Stack: j.Stack, Env: env,
	}, log)
	if errors.Is(buildCtx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("build timed out after %s", w.BuildTimeout)
	}
	if err != nil {
		return "", err
	}
	if err := w.Svc.SetJobBuilt(ctx, j.DeploymentID, image, built); err != nil {
		return "", err
	}
	fmt.Fprintf(log, "==> Build finished in %s\n", service.FormatDuration(time.Since(start)))
	return image, nil
}

// logSink buffers job output and flushes it to the database every second, so
// clients can follow builds live.
type logSink struct {
	svc    *service.Service
	id     int64
	mu     sync.Mutex
	buf    bytes.Buffer
	done   chan struct{}
	closed bool
	wg     sync.WaitGroup
}

func newLogSink(svc *service.Service, id int64) *logSink {
	l := &logSink{svc: svc, id: id, done: make(chan struct{})}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				l.flush()
			case <-l.done:
				l.flush()
				return
			}
		}
	}()
	return l
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logSink) flush() {
	l.mu.Lock()
	chunk := l.buf.String()
	l.buf.Reset()
	l.mu.Unlock()
	if chunk != "" {
		l.svc.AppendLog(context.Background(), l.id, chunk) //nolint:errcheck
	}
}

// Close flushes the remaining output; safe to call more than once.
func (l *logSink) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	l.mu.Unlock()
	close(l.done)
	l.wg.Wait()
}

// outcome is a job line's result: outcome=ok, or outcome=failed with err
// (never err=<nil>).
func outcome(err error) slog.Attr {
	if err != nil {
		return slog.Group("", "outcome", "failed", "err", err)
	}
	return slog.String("outcome", "ok")
}
