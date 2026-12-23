// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/fodydev/fodycloud/internal/logstats"
)

// newLogger builds the process's logger from FC_LOG_LEVEL (debug, info,
// warn, error; default info) and FC_LOG_FORMAT (text or json; default
// text). Every line carries the server's name (FC_NODE_NAME) when set, so
// logs gathered from several servers stay apart; each part of the process
// adds its component (component="web", "worker", …). Error lines are
// counted per component (logstats) for the platform metrics.
//
// A command (cli: admin, migrate, node notify) prints its result for the
// operator, so it logs at warn unless FC_CLI_LOG_LEVEL says otherwise: it
// doesn't inherit the services' FC_LOG_LEVEL from the container.
func newLogger(w io.Writer, getenv func(string) string, cli bool) (*slog.Logger, error) {
	name, level := "FC_LOG_LEVEL", slog.LevelInfo
	if cli {
		name, level = "FC_CLI_LOG_LEVEL", slog.LevelWarn
	}
	if v := strings.TrimSpace(getenv(name)); v != "" {
		if err := level.UnmarshalText([]byte(v)); err != nil {
			return nil, fmt.Errorf("%s: %q is not debug, info, warn or error", name, v)
		}
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	switch f := strings.TrimSpace(getenv("FC_LOG_FORMAT")); f {
	case "", "text":
		h = slog.NewTextHandler(w, opts)
	case "json":
		h = slog.NewJSONHandler(w, opts)
	default:
		return nil, fmt.Errorf("FC_LOG_FORMAT: %q is not text or json", f)
	}
	log := slog.New(logstats.Wrap(h))
	if n := strings.TrimSpace(getenv("FC_NODE_NAME")); n != "" {
		log = log.With("server", n)
	}
	return log, nil
}
