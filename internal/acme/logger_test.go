// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package acme

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	legolog "github.com/go-acme/lego/v5/log"
)

func TestSetLoggerSendsLegoLinesToOurs(t *testing.T) {
	prev := legolog.Default()
	t.Cleanup(func() { legolog.SetDefault(prev) })
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewTextHandler(&buf, nil)).With("server", "eu-1", "component", "acme"))
	legolog.Info("Registering the account.")
	if got := buf.String(); !strings.Contains(got, "server=eu-1 component=acme") || !strings.Contains(got, "Registering the account.") {
		t.Fatalf("lego's line didn't go through our logger: %q", got)
	}
}
