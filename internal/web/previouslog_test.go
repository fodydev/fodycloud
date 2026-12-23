// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/service"
)

// The Logs tab shows the previous version's output only when a deploy
// saved some, escaped like every log.
func TestLogsTabShowsThePreviousVersion(t *testing.T) {
	w := &Web{Svc: &service.Service{}, Log: logtest.New(t).With("component", "web"), BaseDomain: "fc.test"}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	app := &service.App{Name: "shop", Status: "running", StackConfirmed: true, Region: "eu", Deployment: &service.Deployment{ID: 9}}
	if out := appPage(t, w, app, nil); strings.Contains(out, "Previous version") {
		t.Error("the Previous version card is shown with nothing saved")
	}
	out := appPage(t, w, app, map[string]any{"Previous": map[string]any{"ID": int64(8), "Log": "crashed <b>here</b>\n"}})
	for _, want := range []string{"Previous version", "deployment #8 before it was replaced",
		"crashed &lt;b&gt;here&lt;/b&gt;", `href="/apps/shop/runtime-log?previous=1"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the Logs tab misses %q", want)
		}
	}
}
