// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestIsCommand(t *testing.T) {
	for args, want := range map[string]bool{"serve": false, "dns": false, "dns check": true, "node": false,
		"node notify": true, "admin list-admins": true, "migrate": true, "": true} {
		if got := isCommand(strings.Fields(args)); got != want {
			t.Errorf("isCommand(%q) = %v", args, got)
		}
	}
}

func TestNewLogger(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	var b bytes.Buffer
	log, err := newLogger(&b, env(map[string]string{"FC_LOG_LEVEL": "warn", "FC_LOG_FORMAT": "json", "FC_NODE_NAME": "eu-1"}), false)
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hidden")
	log.Warn("shown")
	if out := b.String(); strings.Contains(out, "hidden") || !strings.Contains(out, `"server":"eu-1"`) || !strings.Contains(out, `"msg":"shown"`) {
		t.Errorf("got %q", out)
	}
	b.Reset()
	log, _ = newLogger(&b, env(map[string]string{"FC_LOG_LEVEL": "debug"}), false)
	log.Debug("detail")
	if !strings.Contains(b.String(), "msg=detail") {
		t.Errorf("debug text: %q", b.String())
	}
	// A command logs at warn, whatever the services' level: its output is
	// its result (FC_CLI_LOG_LEVEL changes it).
	b.Reset()
	log, _ = newLogger(&b, env(map[string]string{"FC_LOG_LEVEL": "debug"}), true)
	log.Info("admin removed")
	log.Warn("careful")
	if out := b.String(); strings.Contains(out, "admin removed") || !strings.Contains(out, "careful") {
		t.Errorf("command at the services' level: %q", out)
	}
	b.Reset()
	log, _ = newLogger(&b, env(map[string]string{"FC_CLI_LOG_LEVEL": "info"}), true)
	log.Info("asked for")
	if !strings.Contains(b.String(), "asked for") {
		t.Errorf("FC_CLI_LOG_LEVEL ignored: %q", b.String())
	}
	for _, bad := range []map[string]string{{"FC_LOG_LEVEL": "loud"}, {"FC_LOG_FORMAT": "xml"}} {
		if _, err := newLogger(&b, env(bad), false); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
