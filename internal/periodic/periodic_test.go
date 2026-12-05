// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package periodic

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestLoggedLogsOutagesOnce(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	results := []error{nil, errors.New("down"), errors.New("down"), errors.New("down"), nil, nil}
	i := 0
	step := Logged(log, "zone", func(context.Context) error { i++; return results[i-1] })
	for range results {
		step(context.Background())
	}
	if got := buf.String(); strings.Count(got, "zone: failing") != 1 || strings.Count(got, "zone: works again") != 1 {
		t.Errorf("log:\n%s", got)
	}
}

func TestRetry(t *testing.T) {
	calls := 0
	err := Retry(context.Background(), 3, time.Millisecond, time.Millisecond, func() error { calls++; return errors.New("no") })
	if err == nil || calls != 3 {
		t.Errorf("gave up after %d calls with %v, want 3 and the error", calls, err)
	}
	calls = 0
	if err := Retry(context.Background(), 5, time.Millisecond, time.Millisecond, func() error {
		calls++
		if calls < 2 {
			return errors.New("blip")
		}
		return nil
	}); err != nil || calls != 2 {
		t.Errorf("%d calls, %v; want success at the second", calls, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls = 0
	if Retry(ctx, 5, time.Hour, time.Hour, func() error { calls++; return errors.New("no") }); calls != 1 {
		t.Errorf("%d calls after ctx's end, want 1", calls)
	}
}

func TestEveryStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	Every(ctx, time.Millisecond, func(context.Context) {
		if n++; n == 3 {
			cancel()
		}
	})
	if n != 3 {
		t.Errorf("ran %d times, want 3", n)
	}
}
