// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/repo"
	"github.com/fodydev/fodycloud/internal/service"
)

// DefaultMoveTimeout bounds the copy of a moving app's data.
const DefaultMoveTimeout = 30 * time.Minute

// DefaultDNSSettle is how long a moved app's name takes to point to its new
// server everywhere: the zone is written every 10 s, copied by the agents
// every 15 s, and cached for its TTL (60 s).
const DefaultDNSSettle = 90 * time.Second

// cleanupEvery is how often the copies moves left behind (a server was
// unreachable) are emptied again.
const cleanupEvery = 2 * time.Minute

// move runs a move job (see service/move.go) on this worker's node, the
// app's new server; the old one is driven through its own Runtime.
func (w *Worker) move(ctx context.Context, j *service.Job, log *logSink) {
	start := time.Now()
	jobCtx, cancel := context.WithTimeout(ctx, w.BuildTimeout+or(w.MoveTimeout, DefaultMoveTimeout))
	defer cancel()
	src, err := w.Svc.Runtime(j.FromNode)
	switched := false
	if err == nil {
		switched, err = w.runMove(jobCtx, j, src, log)
	}
	took := service.FormatDuration(time.Since(start))
	if err != nil {
		fmt.Fprintf(log, "\n==> Move FAILED after %s: %v\n    The app stays on %s.\n", took, err, j.FromNode)
	} else {
		fmt.Fprintf(log, "\n==> Move succeeded in %s\n", took)
	}
	log.Close()
	if !switched {
		if ferr := w.Svc.FinishJob(context.WithoutCancel(ctx), j, err); ferr != nil {
			w.Log.Error("finish move", "err", ferr)
		}
		if err != nil {
			w.emptyNew(context.WithoutCancel(ctx), j)
		}
	}
	w.Log.Info("move finished", "app", j.AppName, "from", j.FromNode, "to", w.Node, "deployment", j.DeploymentID, "err", err)
}

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// runMove does the move; switched reports that the app now runs on the new
// server (CompleteMove), even if cleaning the old one failed.
func (w *Worker) runMove(ctx context.Context, j *service.Job, src node.Runtime, log io.Writer) (switched bool, err error) {
	dst := w.Runtime
	if j.Commit == "" {
		return false, errors.New("the app has no deployed commit to move")
	}
	r, err := repo.Parse(j.RepoURL)
	if err != nil {
		return false, err
	}
	st, err := w.Svc.MoveStorageOf(ctx, j)
	if err != nil {
		return false, err
	}
	fmt.Fprintf(log, "==> Moving %s from %s to %s\n", j.AppName, j.FromNode, w.Node)

	// 1. Build on the new server; the old one keeps serving.
	fmt.Fprintf(log, "==> Building on %s (the app keeps running on %s meanwhile)\n", w.Node, j.FromNode)
	_, env, domains, err := w.Svc.JobConfig(ctx, j)
	if err != nil {
		return false, err
	}
	buildCtx, cancel := context.WithTimeout(ctx, w.BuildTimeout)
	image, commit, err := dst.Build(buildCtx, builder.Spec{AppID: j.AppID, AppName: j.AppName, DeploymentID: j.DeploymentID,
		Repo: r, Branch: j.Branch, Commit: j.Commit, Stack: j.Stack, Env: env}, log)
	cancel()
	if err != nil {
		w.undoMove(context.WithoutCancel(ctx), j, src, false, log)
		return false, err
	}
	if err := w.Svc.SetJobBuilt(ctx, j.DeploymentID, image, commit); err != nil {
		return false, err
	}
	if w.Svc.JobCancelled(ctx, j.DeploymentID) {
		w.undoMove(context.WithoutCancel(ctx), j, src, false, log)
		return false, errors.New("cancelled")
	}
	// From "deploying" on, the app's name points to the new server
	// (AppsZone): its certificate there needs it (HTTP-01).
	if err := w.Svc.SetJobStatus(ctx, j.DeploymentID, "deploying"); err != nil {
		return false, err
	}
	pointed := time.Now()

	// 2. The new server's empty storage, then the copy (the app is
	// offline from here until it starts on the new server).
	stopped := false
	fail := func(err error) (bool, error) {
		w.undoMove(context.WithoutCancel(ctx), j, src, stopped, log)
		return false, err
	}
	if st.Volume {
		if err := dst.CreateVolume(ctx, j.AppName, st.Plan.VolumeSize); err != nil {
			return fail(err)
		}
	}
	if st.DB {
		if err := dst.CreateDB(ctx, j.AppID, st.DBSecret, st.Plan.DBConnections); err != nil {
			return fail(err)
		}
	}
	if st.Cache {
		if err := dst.StartValkey(ctx, j.AppName, st.CacheSecret, st.Plan); err != nil {
			return fail(err)
		}
	}
	// Without data to copy, the old server keeps answering the visitors
	// whose DNS still points to it until the new one serves.
	offline := time.Now()
	if st.Volume || st.DB {
		fmt.Fprintf(log, "==> Stopping the app on %s to copy its data: it is offline until it starts on %s\n", j.FromNode, w.Node)
		stopped = true
		if err := src.Stop(ctx, j.AppName); err != nil {
			return fail(fmt.Errorf("stop the app on %s: %w", j.FromNode, err))
		}
	}
	if st.Volume {
		n, err := copyStream(ctx,
			func(wr io.Writer) error { return src.ExportVolume(ctx, j.AppName, wr) },
			func(rd io.Reader) error { return dst.ImportVolume(ctx, j.AppName, rd) })
		if err != nil {
			return fail(fmt.Errorf("copy the files of %s: %w", deployer.DataDir, err))
		}
		fmt.Fprintf(log, "    files copied (%s compressed)\n", byteSize(n))
	}
	if st.DB {
		n, err := copyStream(ctx,
			func(wr io.Writer) error { return src.DumpDB(ctx, j.AppID, wr) },
			func(rd io.Reader) error { return dst.RestoreDB(ctx, j.AppID, rd) })
		if err != nil {
			return fail(fmt.Errorf("copy the database: %w", err))
		}
		fmt.Fprintf(log, "    database copied (%s)\n", byteSize(n))
	}

	// 3. Start it on the new server (startup and health checks as usual),
	// once the DNS caches hold the new address: the certificate authority
	// checks the app's name there as soon as it starts.
	if wait := or(w.DNSSettle, DefaultDNSSettle) - time.Since(pointed); wait > 0 {
		fmt.Fprintf(log, "==> Waiting %s for the app's address to point to %s everywhere\n", service.FormatDuration(wait.Round(time.Second)), w.Node)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return fail(ctx.Err())
		}
	}
	if err := dst.Deploy(ctx, deployer.Spec{AppName: j.AppName, UserID: j.UserID, DeploymentID: j.DeploymentID,
		Image: image, Plan: st.Plan, Env: env, CustomDomains: domains, HealthPath: j.HealthPath,
		Volume: st.Volume, Cache: st.Cache}, log); err != nil {
		return fail(err)
	}

	// 4. Switch: its DNS name points to the new server within about a minute.
	if err := w.Svc.CompleteMove(context.WithoutCancel(ctx), j); err != nil {
		return fail(err)
	}
	if st.Volume || st.DB {
		fmt.Fprintf(log, "==> The app runs on %s (offline for %s); its address follows within about a minute\n",
			w.Node, service.FormatDuration(time.Since(offline)))
	} else {
		fmt.Fprintf(log, "==> The app runs on %s; its address follows within about a minute\n", w.Node)
	}

	// 5. Empty the old server (retried later if it fails).
	if err := w.empty(context.WithoutCancel(ctx), src, j.AppID, j.AppName); err != nil {
		fmt.Fprintf(log, "    %s still holds a copy of the app; it is removed later (%v)\n", j.FromNode, err)
		w.Log.Warn("move: old server not emptied yet", "app", j.AppName, "node", j.FromNode, "err", err)
	} else if err := w.Svc.MoveCleaned(context.WithoutCancel(ctx), j.DeploymentID); err != nil {
		w.Log.Error("move: record cleanup", "err", err)
	}
	return true, nil
}

// undoMove starts the app again on the old server, if it was stopped. The
// new server is emptied after the move is marked failed (move), which
// points the app's name back to the old server: emptying a server whose
// agent is down takes minutes, the name must not wait for it.
func (w *Worker) undoMove(ctx context.Context, j *service.Job, src node.Runtime, stopped bool, log io.Writer) {
	if !stopped {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if _, err := src.Start(ctx, j.AppName); err != nil {
		fmt.Fprintf(log, "    could not start the app again on %s: %v\n", j.FromNode, err)
		w.Log.Error("move: restart on the old server", "app", j.AppName, "node", j.FromNode, "err", err)
	} else {
		fmt.Fprintf(log, "==> The app runs again on %s\n", j.FromNode)
	}
}

// emptyNew removes what a failed move left on the new server (this one);
// if it can't now, RunMoveCleanups does later.
func (w *Worker) emptyNew(ctx context.Context, j *service.Job) {
	if err := w.empty(ctx, w.Runtime, j.AppID, j.AppName); err != nil {
		w.Log.Warn("move: new server not emptied yet", "app", j.AppName, "node", w.Node, "err", err)
		return
	}
	if err := w.Svc.MoveCleaned(ctx, j.DeploymentID); err != nil {
		w.Log.Error("move: record cleanup", "err", err)
	}
}

// empty removes everything of an app from a server (it runs elsewhere).
func (w *Worker) empty(ctx context.Context, rt node.Runtime, appID int64, app string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	errs := []error{rt.Remove(ctx, app), rt.RemoveValkey(ctx, app)}
	if err := rt.RemoveVolume(ctx, app); err != nil && !rt.VolumeMissing(ctx, app) {
		errs = append(errs, err)
	}
	errs = append(errs, rt.DropDB(ctx, appID)) // IF EXISTS: fine without a database
	return errors.Join(errs...)
}

// recoverMoves runs when the worker starts: moves a restart of the control
// plane interrupted are undone (the app runs again on its old server, the
// new one is emptied) before FailInterrupted marks them failed.
func (w *Worker) recoverMoves(ctx context.Context) {
	jobs, err := w.Svc.InterruptedMoves(ctx, w.Node)
	if err != nil {
		w.Log.Error("recover interrupted moves", "err", err)
		return
	}
	for _, j := range jobs {
		src, err := w.Svc.Runtime(j.FromNode)
		if err != nil {
			w.Log.Error("recover interrupted move", "app", j.AppName, "err", err)
			continue
		}
		// Started again on the old server; FailInterrupted then marks it
		// failed, and RunMoveCleanups empties this server.
		w.Log.Info("undoing an interrupted move", "app", j.AppName, "from", j.FromNode, "to", w.Node)
		w.undoMove(ctx, j, src, true, io.Discard)
	}
}

// RunMoveCleanups empties, every cleanupEvery, the servers that moves to
// this node left a copy of an app on.
func (w *Worker) RunMoveCleanups(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(cleanupEvery):
		}
		list, err := w.Svc.PendingMoveCleanups(ctx, w.Node)
		if err != nil {
			w.Log.Error("pending move cleanups", "err", err)
			continue
		}
		for _, m := range list {
			rt, err := w.Svc.Runtime(m.Node)
			if err == nil {
				err = w.empty(ctx, rt, m.AppID, m.AppName)
			}
			if err == nil {
				err = w.Svc.MoveCleaned(ctx, m.DeploymentID)
			}
			if err != nil {
				w.Log.Warn("move: copy of an app not emptied yet", "app", m.AppName, "node", m.Node, "err", err)
			} else {
				w.Log.Info("move: copy of an app emptied", "app", m.AppName, "node", m.Node)
			}
		}
	}
}

// copyStream pipes an export into an import, and returns the bytes copied.
// When one side fails, the other is stopped.
func copyStream(ctx context.Context, export func(io.Writer) error, imp func(io.Reader) error) (int64, error) {
	pr, pw := io.Pipe()
	cw := &countWriter{w: pw}
	done := make(chan error, 1)
	go func() {
		err := export(cw)
		pw.CloseWithError(err)
		done <- err
	}()
	ierr := imp(pr)
	if ierr == nil {
		io.Copy(io.Discard, pr) //nolint:errcheck // let the export finish
	}
	pr.CloseWithError(errors.Join(ierr, io.ErrClosedPipe))
	var eerr error
	select {
	case eerr = <-done:
	case <-ctx.Done():
		eerr = ctx.Err()
	}
	if eerr != nil && ierr == nil {
		return cw.n, fmt.Errorf("on the old server: %w", eerr)
	}
	if ierr != nil {
		return cw.n, fmt.Errorf("on the new server: %w", ierr)
	}
	return cw.n, nil
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func byteSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d kB", (n+1023)>>10)
	}
}
