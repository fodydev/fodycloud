// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package logstats

import (
	"io"
	"log/slog"
	"testing"
)

func TestErrorsCountedByComponent(t *testing.T) {
	log := slog.New(Wrap(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError + 4})))
	before := Errors()["worker-test"]
	w := log.With("component", "worker-test")
	w.Error("failed")
	w.Warn("not counted")
	log.Error("inline", "component", "worker-test")
	if got := Errors()["worker-test"] - before; got != 2 {
		t.Errorf("counted %d errors, want 2 (even when the level hides them)", got)
	}
}
