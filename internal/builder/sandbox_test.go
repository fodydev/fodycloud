// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package builder

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestSandboxWrap(t *testing.T) {
	sb := &Sandbox{Image: "sha256:abc", Volume: "fodycloud_controlplane-work", Root: "/var/lib/fodycloud",
		Network: "fodycloud-build", Memory: "1g", CPUs: 1.5}
	cmd := exec.Command("/usr/local/bin/railpack", "prepare", "/var/lib/fodycloud/work/detect-7/src")
	cmd.Env = []string{"PATH=/host/bin", "HOME=/var/lib/fodycloud/work/detect-7", "FOO=a b"}
	got, err := sb.Wrap(t.Context(), "/var/lib/fodycloud/work/detect-7", cmd)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(got.Args, " ")
	for _, want := range []string{
		"run --rm -i --name fc-sandbox-",
		"--network fodycloud-build",
		"--user 65534:65534",
		"--cap-drop ALL --security-opt no-new-privileges:true",
		"--memory 1g --memory-swap 1g --cpus 1.5 --pids-limit 512",
		"--mount type=volume,src=fodycloud_controlplane-work,dst=/var/lib/fodycloud/work/detect-7,volume-subpath=work/detect-7",
		"--entrypoint railpack",
		"--env HOME=/var/lib/fodycloud/work/detect-7 --env FOO=a b sha256:abc prepare /var/lib/fodycloud/work/detect-7/src",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in\n%s", want, args)
		}
	}
	if strings.Contains(args, "/host/bin") || strings.Contains(args, "--workdir") {
		t.Errorf("the caller's PATH or a --workdir reached the sandbox: %s", args)
	}
	for _, bad := range []string{"/var/lib/fodycloud", "/var/lib/fodycloud/../etc", "/etc/x", "/var/lib/fodycloudx/y"} {
		if _, err := sb.Wrap(t.Context(), bad, exec.Command("git")); err == nil {
			t.Errorf("Wrap accepted %s, outside a job folder", bad)
		}
	}
}

func TestNoSandboxRunsInPlace(t *testing.T) {
	var sb *Sandbox
	cmd := exec.Command("git", "version")
	got, err := sb.Wrap(t.Context(), "/anywhere", cmd)
	if err != nil || got != cmd || !slices.Equal(got.Args, []string{"git", "version"}) {
		t.Fatalf("Wrap without a sandbox changed the command: %v %v", got.Args, err)
	}
	if err := sb.Prepare("/anywhere"); err != nil {
		t.Fatal(err)
	}
}

func TestWriteInRepoReplacesLinks(t *testing.T) {
	src, outside := t.TempDir(), t.TempDir()
	target := outside + "/secret"
	if err := exec.Command("sh", "-c", "echo keep > "+target+" && ln -s "+target+" "+src+"/"+ConfigFile).Run(); err != nil {
		t.Fatal(err)
	}
	if err := writeInRepo(src, ConfigFile, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("cat", target).Output()
	if string(out) != "keep\n" {
		t.Errorf("the link's target was written: %q", out)
	}
	got, _ := exec.Command("cat", src+"/"+ConfigFile).Output()
	if string(got) != "{}" {
		t.Errorf("config not written: %q", got)
	}
}
