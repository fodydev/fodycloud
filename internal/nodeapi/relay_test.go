// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/builder"
	"github.com/fodydev/fodycloud/internal/node"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/repo"
)

// relaying starts the control plane's relay for h and returns a CLI's hub
// that sends its operations there.
func relaying(t *testing.T, h *Hub) *Hub {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "relay.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go h.ServeRelay(ctx, sock) //nolint:errcheck
	for range 100 {            // until it listens
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return &Hub{Relay: sock, Log: h.Log}
}

func TestCLIRelaysThroughTheControlPlane(t *testing.T) {
	f := &fake{}
	h, _ := setup(t, f, "fcn_good")
	rt := relaying(t, h).Runtime("cm-1")
	ctx := context.Background()

	if err := rt.Stop(ctx, "blog"); err != nil {
		t.Fatalf("Stop through the relay: %v", err)
	}
	if len(f.stopped) != 1 || f.stopped[0] != "blog" {
		t.Errorf("the agent stopped %v, want [blog]", f.stopped)
	}
	if err := rt.ApplyLimits(ctx, "blog", plans.Plan{CPUs: 2, Memory: "4g"}); err != nil || f.limits.Memory != "4g" {
		t.Errorf("ApplyLimits: %v, %+v", err, f.limits)
	}
	if err := rt.Stop(ctx, "broken"); err == nil || err.Error() != "no such container" || errors.Is(err, node.ErrUnreachable) {
		t.Errorf("Stop(broken) = %v, want the node's own error", err)
	}
	if ok, err := rt.Start(ctx, "has-one"); !ok || err != nil {
		t.Errorf("Start = %v, %v (the value must come back)", ok, err)
	}
	var log strings.Builder
	img, _, err := rt.Build(ctx, builder.Spec{AppName: "blog", Repo: repo.Repo{CloneURL: "https://x/y.git"}}, &log)
	if err != nil || img != "fodycloud/app-blog:7" || !strings.Contains(log.String(), "step 2 of blog") {
		t.Errorf("Build = %q, %v, output %q", img, err, log.String())
	}
}

func TestCLIRelayKeepsUnreachable(t *testing.T) {
	h, _ := setup(t, &fake{}, "fcn_bad") // the agent can't authenticate
	err := relaying(t, h).Runtime("cm-1").Stop(context.Background(), "blog")
	if !errors.Is(err, node.ErrUnreachable) || !strings.Contains(err.Error(), "didn't take the operation") {
		t.Fatalf("Stop = %v, want the control plane's ErrUnreachable", err)
	}
}

func TestCLIWithoutControlPlane(t *testing.T) {
	cli := &Hub{Relay: filepath.Join(t.TempDir(), "none.sock")}
	err := cli.Runtime("cm-1").Stop(context.Background(), "blog")
	if !errors.Is(err, node.ErrUnreachable) || !strings.Contains(err.Error(), "start it, then retry") {
		t.Fatalf("Stop = %v, want ErrUnreachable saying to start the control plane", err)
	}
}
