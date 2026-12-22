// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/appsdns"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/periodic"
	"github.com/fodydev/fodycloud/internal/service"
)

// cleanupEvery is how often the copies moves left behind (a server was
// unreachable) are emptied again.
const cleanupEvery = 2 * time.Minute

// restartTimeout bounds starting the app again on its old server.
const restartTimeout = 5 * time.Minute

// The other servers' apps DNS during a move: one whose copy of the zone is
// older than zoneCutOff before the app stops has lost the control plane,
// and every copy must have the app's new address within dnsWaitMax.
const (
	zoneCutOff = 2 * time.Minute
	dnsWaitMax = 5 * time.Minute
)

// move runs a move job (see service/move.go) on this worker's node, the
// app's new server; the old one is driven through its own Runtime.
func (w *Worker) move(ctx context.Context, j *service.Job, log *logSink) {
	start := time.Now()
	jobCtx, cancel := context.WithTimeout(ctx, w.BuildTimeout+cmp.Or(w.MoveTimeout, service.DefaultMoveTimeout))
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
	w.Log.Info("move finished", "app", j.AppName, "from", j.FromNode, "to", w.Node, "deployment", j.DeploymentID, outcome(err))
}

// runMove does the move; switched reports that the app now runs on the new
// server (CompleteMove), even if emptying the old one failed.
func (w *Worker) runMove(ctx context.Context, j *service.Job, src node.Runtime, log io.Writer) (switched bool, err error) {
	if j.Commit == "" {
		return false, errors.New("the app has no deployed commit to move")
	}
	st, err := w.Svc.MoveStorageOf(ctx, j)
	if err != nil {
		return false, err
	}
	fmt.Fprintf(log, "==> Moving %s from %s to %s\n", j.AppName, j.FromNode, w.Node)

	// 1. Build on the new server; the old one keeps serving.
	fmt.Fprintf(log, "==> Building on %s (the app keeps running on %s meanwhile)\n", w.Node, j.FromNode)
	image, err := w.build(ctx, j, j.Commit, log)
	if err != nil {
		return false, err
	}
	if w.Svc.JobCancelled(ctx, j.DeploymentID) {
		return false, errors.New("cancelled")
	}
	// A stopped app (or a suspended account's) moves its data, and stays
	// stopped on the new server.
	start, err := w.Svc.MoveShouldStart(ctx, j.AppID)
	if err != nil {
		return false, err
	}
	if !start {
		fmt.Fprintf(log, "==> The app is stopped: it moves without starting on %s\n", w.Node)
	}
	// From "deploying" on, the app's name points to the new server
	// (AppsZone): its certificate there needs it (HTTP-01).
	if err := w.Svc.SetJobStatus(ctx, j.DeploymentID, "deploying"); err != nil {
		return false, err
	}
	pointed := time.Now()

	// 2. The new server's empty storage, then the copy: the app is offline
	// from the stop until it starts on the new server. Any failure from
	// here starts it again on the old server.
	stopped := false
	fail := func(err error) (bool, error) {
		w.undoMove(context.WithoutCancel(ctx), j, src, stopped, log)
		return false, err
	}
	if start {
		// Before the app stops: a server cut off from the control plane
		// would keep sending visitors to the old one.
		if stale, err := w.Svc.StaleZoneCopies(ctx, time.Now().Add(-zoneCutOff)); err != nil {
			return fail(err)
		} else if len(stale) > 0 {
			return fail(fmt.Errorf("the apps DNS of %s hasn't been updated for over %s (its agent can't reach the control plane): try again once it can",
				strings.Join(stale, ", "), service.FormatDuration(zoneCutOff)))
		}
	}
	if err := w.prepareStorage(ctx, j, st, start); err != nil {
		return fail(err)
	}
	offline := time.Now()
	if st.Volume || st.DB {
		fmt.Fprintf(log, "==> Stopping the app on %s to copy its data: it is offline until it starts on %s\n", j.FromNode, w.Node)
		stopped = true
		if err := src.Stop(ctx, j.AppName); err != nil {
			return fail(fmt.Errorf("stop the app on %s: %w", j.FromNode, err))
		}
		if err := w.copyData(ctx, j, src, st, log); err != nil {
			return fail(err)
		}
	}
	// (Without data to copy, the old server keeps answering the visitors
	// whose DNS still points to it; those whose DNS already points to the
	// new one get the "moving" page until it serves, about DNSSettle.)

	// 3. Start it on the new server (startup and health checks as usual),
	// once the DNS caches hold the new address: the certificate authority
	// checks the app's name there as soon as it starts. A stopped app
	// starts later, when its student starts it (StartApp redeploys it).
	if start {
		if err := w.waitDNS(ctx, pointed, log); err != nil {
			return fail(err)
		}
		_, env, err := w.Svc.JobConfig(ctx, j)
		if err != nil {
			return fail(err)
		}
		replaced, err := w.Runtime.Deploy(ctx, deployer.Spec{AppName: j.AppName, UserID: j.UserID, DeploymentID: j.DeploymentID,
			Image: image, Plan: st.Plan, Env: env, HealthPath: j.HealthPath,
			Volume: st.Volume, Cache: st.Cache}, log)
		if err != nil {
			return fail(err)
		}
		w.keepReplaced(ctx, j, replaced)
	}

	// 4. Switch: its DNS name points to the new server within about a minute.
	running, err := w.Svc.CompleteMove(context.WithoutCancel(ctx), j, start)
	if err != nil {
		return fail(err)
	}
	if start && !running {
		// Stopped or suspended while it started here.
		w.stopNew(context.WithoutCancel(ctx), j, log)
	}
	if !running {
		fmt.Fprintf(log, "==> The app's data is on %s; the app stays stopped\n", w.Node)
	} else if stopped {
		fmt.Fprintf(log, "==> The app runs on %s (offline for %s); its address follows within about a minute\n",
			w.Node, service.FormatDuration(time.Since(offline)))
	} else {
		fmt.Fprintf(log, "==> The app runs on %s; its address follows within about a minute\n", w.Node)
	}

	// 5. Empty the old server (retried later if it fails).
	w.emptyOld(context.WithoutCancel(ctx), j, src, log)
	return true, nil
}

// prepareStorage creates the app's empty volume and database on the new
// server, and starts its cache there (empty: a cache isn't copied) when the
// app starts.
func (w *Worker) prepareStorage(ctx context.Context, j *service.Job, st service.MoveStorage, start bool) error {
	dst := w.Runtime
	if st.Volume {
		if err := dst.CreateVolume(ctx, j.AppName, st.Plan.VolumeSize); err != nil {
			return err
		}
	}
	if st.DB {
		if err := dst.CreateDB(ctx, j.AppID, st.DBSecret, st.Plan.DBConnections); err != nil {
			return err
		}
	}
	if st.Cache && start {
		return dst.StartValkey(ctx, j.AppName, st.CacheSecret, st.Plan)
	}
	return nil
}

// copyData streams the app's files and database from the old server to the
// new one (the app is stopped on the old one).
func (w *Worker) copyData(ctx context.Context, j *service.Job, src node.Runtime, st service.MoveStorage, log io.Writer) error {
	dst := w.Runtime
	if st.Volume {
		n, err := copyStream(ctx,
			func(wr io.Writer) error { return src.ExportVolume(ctx, j.AppName, wr) },
			func(rd io.Reader) error { return dst.ImportVolume(ctx, j.AppName, rd) })
		if err != nil {
			return fmt.Errorf("copy the files of %s: %w", deployer.DataDir, err)
		}
		fmt.Fprintf(log, "    files copied (%s compressed)\n", service.HumanBytes(n))
	}
	if st.DB {
		n, err := copyStream(ctx,
			func(wr io.Writer) error { return src.DumpDB(ctx, j.AppID, wr) },
			func(rd io.Reader) error { return dst.RestoreDB(ctx, j.AppID, rd) })
		if err != nil {
			return fmt.Errorf("copy the database: %w", err)
		}
		fmt.Fprintf(log, "    database copied (%s)\n", service.HumanBytes(n))
	}
	return nil
}

// waitDNS waits until every server's apps DNS has the zone as of pointed
// (when the app's name started pointing to the new server), then, when the
// new server must get the app's certificate itself (HTTP-01: no wildcard
// from the control plane), until DNSSettle has passed since pointed, and
// the TTL since the last copy arrived when one was late, so the CA sees
// the new address.
func (w *Worker) waitDNS(ctx context.Context, pointed time.Time, log io.Writer) error {
	settle := !w.Svc.WildcardCerts()
	deadline := pointed
	if settle {
		deadline = pointed.Add(cmp.Or(w.DNSSettle, service.DefaultDNSSettle))
	}
	limit := time.Now().Add(dnsWaitMax)
	for waited := false; ; waited = true {
		stale, err := w.Svc.StaleZoneCopies(ctx, pointed)
		if err != nil {
			return err
		}
		if len(stale) == 0 {
			if waited && settle {
				deadline = later(deadline, time.Now().Add(appsdns.TTL*time.Second))
			}
			break
		}
		if time.Now().After(limit) {
			return fmt.Errorf("the apps DNS of %s didn't get the app's new address within %s (its agent can't reach the control plane)",
				strings.Join(stale, ", "), service.FormatDuration(dnsWaitMax))
		}
		if !waited {
			fmt.Fprintf(log, "==> Waiting for the DNS of %s to get the app's new address\n", strings.Join(stale, ", "))
		}
		periodic.Sleep(ctx, 5*time.Second)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	wait := time.Until(deadline)
	if wait <= 0 {
		return nil
	}
	fmt.Fprintf(log, "==> Waiting %s for the app's address to point to %s everywhere\n", service.FormatDuration(wait.Round(time.Second)), w.Node)
	periodic.Sleep(ctx, wait)
	return ctx.Err()
}

// stopNew stops the app on the new server after the switch: it was
// stopped, or its account suspended, while it started there.
func (w *Worker) stopNew(ctx context.Context, j *service.Job, log io.Writer) {
	err := errors.Join(w.Runtime.Stop(ctx, j.AppName), w.Runtime.StopValkey(ctx, j.AppName))
	if err != nil {
		fmt.Fprintf(log, "    could not stop the app on %s: %v\n", w.Node, err)
		w.Log.Error("move: stop on the new server", "app", j.AppName, "node", w.Node, "err", err)
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// emptyOld removes the app from its old server after the switch; if it
// can't now, RunMoveCleanups does later.
func (w *Worker) emptyOld(ctx context.Context, j *service.Job, src node.Runtime, log io.Writer) {
	if err := w.Svc.EmptyMoveCopy(ctx, src, j.FromNode, j.AppID, j.AppName); err != nil {
		fmt.Fprintf(log, "    %s still holds a copy of the app; it is removed later (%v)\n", j.FromNode, err)
		w.Log.Warn("move: old server not emptied yet", "app", j.AppName, "node", j.FromNode, "err", err)
	} else if err := w.Svc.MoveCleaned(ctx, j.DeploymentID); err != nil {
		w.Log.Error("move: record cleanup", "err", err)
	}
}

// undoMove starts the app again on the old server, if the move stopped it
// and it should run (not stopped or suspended meanwhile). The
// new server is emptied after the move is marked failed (move), which
// points the app's name back to the old server: emptying a server whose
// agent is down takes minutes, the name must not wait for it.
func (w *Worker) undoMove(ctx context.Context, j *service.Job, src node.Runtime, stopped bool, log io.Writer) {
	if !stopped {
		return
	}
	if start, err := w.Svc.MoveShouldStart(ctx, j.AppID); err != nil || !start {
		if err != nil {
			w.Log.Error("move: restart on the old server", "app", j.AppName, "err", err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(ctx, restartTimeout)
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
	if err := w.Svc.EmptyMoveCopy(ctx, w.Runtime, w.Node, j.AppID, j.AppName); err != nil {
		w.Log.Warn("move: new server not emptied yet", "app", j.AppName, "node", w.Node, "err", err)
		return
	}
	if err := w.Svc.MoveCleaned(ctx, j.DeploymentID); err != nil {
		w.Log.Error("move: record cleanup", "err", err)
	}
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
	periodic.Sleep(ctx, cleanupEvery) // after recoverMoves and FailInterrupted
	periodic.Every(ctx, cleanupEvery, func(ctx context.Context) {
		list, err := w.Svc.PendingMoveCleanups(ctx, w.Node)
		if err != nil {
			w.Log.Error("pending move cleanups", "err", err)
			return
		}
		for _, m := range list {
			rt, err := w.Svc.Runtime(m.Node)
			if err == nil {
				err = w.Svc.EmptyMoveCopy(ctx, rt, m.Node, m.AppID, m.AppName)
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
	})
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
