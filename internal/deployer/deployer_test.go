// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package deployer

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/dockercli"
	"github.com/fodydev/fodycloud/internal/plans"
)

func TestLabels(t *testing.T) {
	d := &Deployer{Network: "fodycloud-apps", AppsDomain: "apps.fodycloud.internal", AppPort: 8080,
		AppsCertResolver: "dns"}
	l := d.Labels(Spec{AppName: "blog", UserID: 7, DeploymentID: 42})
	want := map[string]string{
		"fodycloud.app":                                           "blog",
		"fodycloud.user":                                          "7",
		"fodycloud.deployment":                                    "42",
		"traefik.enable":                                          "true",
		"traefik.docker.network":                                  "fodycloud-apps",
		"traefik.http.routers.app-blog.rule":                      "Host(`blog.apps.fodycloud.internal`)",
		"traefik.http.routers.app-blog.tls.certresolver":          "dns",
		"traefik.http.services.app-blog.loadbalancer.server.port": "8080",
	}
	for k, v := range want {
		if l[k] != v {
			t.Errorf("label %s = %q, want %q", k, l[k], v)
		}
	}
	// No ACME (local tests): no certresolver labels at all.
	d.AppsCertResolver = ""
	l = d.Labels(Spec{AppName: "blog"})
	if _, ok := l["traefik.http.routers.app-blog.tls.certresolver"]; ok {
		t.Error("certresolver label set without ACME")
	}
	if _, ok := l["traefik.http.routers.app-blog-custom.rule"]; ok {
		t.Error("custom router set without custom domains")
	}
}

func TestLimitArgs(t *testing.T) {
	p := plans.Plan{CPUs: 0.25, Memory: "256m", Disk: "1G", Pids: 128}
	d := &Deployer{DiskQuota: true}
	run := d.LimitArgs(p, false)
	for _, want := range []string{"0.25", "256m", "128", "size=1G"} {
		if !slices.Contains(run, want) {
			t.Errorf("run args %v missing %s", run, want)
		}
	}
	if slices.Contains(d.LimitArgs(p, true), "size=1G") {
		t.Error("docker update cannot change storage size")
	}
	d.DiskQuota = false
	if slices.Contains(d.LimitArgs(p, false), "--storage-opt") {
		t.Error("storage-opt used without quota support")
	}
}

func TestStateHealthy(t *testing.T) {
	cases := []struct {
		st   state
		want bool
	}{
		{state{Running: true}, true},
		{state{Running: true, RestartCount: 3}, false}, // crash loop caught while briefly running
		{state{Running: true, Restarting: true}, false},
		{state{Running: false, ExitCode: 0}, false},
	}
	for _, c := range cases {
		if got := c.st.Healthy(); got != c.want {
			t.Errorf("%+v.Healthy() = %v, want %v", c.st, got, c.want)
		}
	}
}

func TestParseStatus(t *testing.T) {
	cases := map[string]int{
		"HTTP/1.1 200 OK\r\nContent-Type: text/plain": 200,
		"HTTP/1.0 302 Found":                          302,
		"HTTP/1.1 503 Service Unavailable":            503,
	}
	for in, want := range cases {
		if got, ok := ParseStatus(in); !ok || got != want {
			t.Errorf("ParseStatus(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "hello", "HTTP/1.1 abc", "SSH-2.0-OpenSSH", "HTTP/1.1 999 x"} {
		if _, ok := ParseStatus(bad); ok {
			t.Errorf("ParseStatus(%q) accepted", bad)
		}
	}
}

func TestHealthArgsUseOnlyTheMarker(t *testing.T) {
	args := strings.Join(healthArgs(), " ")
	if !strings.Contains(args, "[ -e "+readyMarker+" ]") || !strings.Contains(args, "--health-start-interval 1s") {
		t.Fatalf("health args = %q", args)
	}
}

// fakeDocker is a docker CLI for removePrevious: three containers of the
// app, where fc-app-blog-5's output can't be read and fc-app-blog-4 has no
// deployment label; "rm" calls are recorded in the returned file.
func fakeDocker(t *testing.T) (*dockercli.Docker, string) {
	t.Helper()
	dir := t.TempDir()
	removed := filepath.Join(dir, "removed")
	script := `#!/bin/sh
case "$1" in
ps) printf 'fc-app-blog-7\nfc-app-blog-6\nfc-app-blog-5\nfc-app-blog-4\n' ;;
inspect) case "$4" in fc-app-blog-4) echo "" ;; *) echo "${4##*-}" ;; esac ;;
logs) case "$5" in fc-app-blog-5) echo "no such container" >&2; exit 1 ;; *) echo "line of $5" ;; esac ;;
rm) echo "$3" >>"` + removed + `" ;;
esac
`
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &dockercli.Docker{Bin: bin}, removed
}

// A deploy removes every previous container, and returns the output of
// those it could read, with the deployment of their label.
func TestRemovePreviousKeepsTheirOutput(t *testing.T) {
	docker, removed := fakeDocker(t)
	d := &Deployer{Docker: docker}
	got := d.removePrevious(context.Background(), "blog", "fc-app-blog-7", io.Discard)
	if len(got) != 1 || got[0].DeploymentID != 6 || got[0].Log != "line of fc-app-blog-6\n" {
		t.Fatalf("replaced = %+v, want only deployment 6 with its output", got)
	}
	rm, _ := os.ReadFile(removed)
	if string(rm) != "fc-app-blog-6\nfc-app-blog-5\nfc-app-blog-4\n" {
		t.Errorf("removed %q, want every previous container and not the new one", rm)
	}
}

// listenDocker is a docker CLI for checkListening: the app's process stays
// up, and the probe connects from its call number `listensAt` on (0:
// never). "rm" calls are recorded in the returned file.
func listenDocker(t *testing.T, listensAt int) (*dockercli.Docker, string) {
	t.Helper()
	dir := t.TempDir()
	removed, calls := filepath.Join(dir, "removed"), filepath.Join(dir, "calls")
	script := `#!/bin/sh
case "$1" in
inspect) echo '{"State":{"Running":true,"Restarting":false,"ExitCode":0},"RestartCount":0}' ;;
run) echo x >>"` + calls + `"; n=$(wc -l <"` + calls + `"); cat >/dev/null
  if [ ` + strconv.Itoa(listensAt) + ` -gt 0 ] && [ "$n" -ge ` + strconv.Itoa(listensAt) + ` ]; then exit 0; fi
  echo "nc: can't connect to remote host (127.0.0.1): Connection refused" >&2; exit 1 ;;
logs) echo "starting slowly" ;;
rm) echo "$3" >>"` + removed + `" ;;
esac
`
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &dockercli.Docker{Bin: bin}, removed
}

// An app that listens on the third probe is ready then.
func TestCheckListeningWaitsForThePort(t *testing.T) {
	docker, _ := listenDocker(t, 3)
	d := &Deployer{Docker: docker, AppPort: 8080, ProbeImage: "busybox", listenEvery: 10 * time.Millisecond}
	var log strings.Builder
	if err := d.checkListening(context.Background(), "fc-app-blog-7", &log); err != nil {
		t.Fatalf("checkListening: %v\n%s", err, log.String())
	}
	if !strings.Contains(log.String(), "Waiting for the app to listen on port 8080") || !strings.Contains(log.String(), "Listening after") {
		t.Errorf("log = %q", log.String())
	}
}

// An app that never listens fails with its output in the log.
func TestCheckListeningGivesUp(t *testing.T) {
	docker, _ := listenDocker(t, 0)
	d := &Deployer{Docker: docker, AppPort: 8080, ProbeImage: "busybox",
		HealthTimeout: 50 * time.Millisecond, listenEvery: 10 * time.Millisecond}
	var log strings.Builder
	err := d.checkListening(context.Background(), "fc-app-blog-7", &log)
	if err == nil || !strings.Contains(err.Error(), "didn't listen on $PORT (8080)") {
		t.Fatalf("err = %v, want a refusal naming the port", err)
	}
	if !strings.Contains(log.String(), "starting slowly") {
		t.Errorf("log = %q, want the app's last output", log.String())
	}
}
