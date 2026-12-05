// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package periodic runs the platform's background work at fixed intervals.
package periodic

import (
	"context"
	"log/slog"
	"time"
)

// Every calls fn at once, then every d after it returns, until ctx is
// cancelled.
func Every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	for ctx.Err() == nil {
		fn(ctx)
		Sleep(ctx, d)
	}
}

// Logged turns work that can fail into a step for Every. The first failure
// of a series is logged as a warning, and the first success after it, so an
// outage logs two lines, not one per run. Failures caused by ctx's end
// aren't logged.
func Logged(log *slog.Logger, what string, fn func(context.Context) error) func(context.Context) {
	failing := false
	return func(ctx context.Context) {
		err := fn(ctx)
		switch {
		case err != nil && !failing && ctx.Err() == nil:
			log.Warn(what+": failing (retrying)", "err", err)
			failing = true
		case err == nil && failing:
			log.Info(what + ": works again")
			failing = false
		}
	}
}

// Sleep waits for d, or until ctx is cancelled.
func Sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Retry calls fn until it succeeds, at most attempts times, waiting first,
// then twice as long each time up to most, in between; ctx's end stops it.
// It returns fn's last error.
func Retry(ctx context.Context, attempts int, first, most time.Duration, fn func() error) error {
	wait := first
	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil || attempt >= attempts || ctx.Err() != nil {
			return err
		}
		Sleep(ctx, wait)
		wait = min(wait*2, most)
	}
}
