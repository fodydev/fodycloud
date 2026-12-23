// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package builder

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SandboxUID is the user the sandbox runs as (nobody). The job's folder is
// given to it before each command.
const SandboxUID = 65534

// Sandbox runs the commands that read a student's repository (git, and
// railpack prepare with mise) in a throwaway container instead of the
// control plane's or the agent's own, which hold the Docker socket (root on
// the host) and the platform's credentials. The container runs the same
// image, as nobody, with every capability dropped, no new privileges,
// memory and process limits, on the build network (internet only), and sees
// only the job's own folder of the work volume: mounted with
// volume-subpath, at the same path as in the caller, so the commands' paths
// don't change and one job can't reach another's files.
type Sandbox struct {
	Docker  string // docker binary ("docker")
	Image   string // the control plane's image
	Volume  string // the work volume's name
	Root    string // where the caller mounts it, e.g. /var/lib/fodycloud
	Network string // the build network
	Memory  string // e.g. "1g"
	CPUs    float64
}

// Enabled reports whether commands run in the sandbox.
func (s *Sandbox) Enabled() bool { return s != nil && s.Image != "" && s.Volume != "" }

// Prepare gives dir (a job's folder, under Root) to the sandbox's user. Call
// it before Wrap, once the folder exists.
func (s *Sandbox) Prepare(dir string) error {
	if !s.Enabled() {
		return nil
	}
	if _, err := s.subpath(dir); err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, SandboxUID, SandboxUID)
	})
}

func (s *Sandbox) subpath(dir string) (string, error) {
	rel, err := filepath.Rel(s.Root, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("sandbox: %s is not inside %s", dir, s.Root)
	}
	return rel, nil
}

// Wrap returns cmd run in the sandbox, with dir (its job's folder) as the
// only files it sees. cmd's arguments, environment, input and outputs are
// kept; cancelling its context removes the container. Without a sandbox,
// cmd is returned as is.
func (s *Sandbox) Wrap(ctx context.Context, dir string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !s.Enabled() {
		return cmd, nil
	}
	sub, err := s.subpath(dir)
	if err != nil {
		return nil, err
	}
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	name := "fc-sandbox-" + hex.EncodeToString(id[:])
	args := []string{"run", "--rm", "-i", "--name", name,
		"--network", s.Network,
		"--user", fmt.Sprintf("%d:%d", SandboxUID, SandboxUID),
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--memory", s.Memory, "--memory-swap", s.Memory,
		"--cpus", strconv.FormatFloat(s.CPUs, 'f', -1, 64),
		"--pids-limit", "512",
		"--log-driver", "none",
		"--label", "fodycloud.sandbox=1",
		"--mount", fmt.Sprintf("type=volume,src=%s,dst=%s,volume-subpath=%s", s.Volume, dir, sub),
		// No --workdir: Docker creates it as root (mode 755) over the
		// mounted folder, which the sandbox's user then can't write to.
		// The commands take absolute paths.
		"--entrypoint", filepath.Base(cmd.Args[0]),
	}
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "PATH=") {
			continue // the image's own
		}
		args = append(args, "--env", kv)
	}
	args = append(append(args, s.Image), cmd.Args[1:]...)
	docker := cmp.Or(s.Docker, "docker")
	out := exec.CommandContext(ctx, docker, args...)
	out.Env = os.Environ() // the docker CLI's own settings (DOCKER_HOST…)
	out.Stdin, out.Stdout, out.Stderr = cmd.Stdin, cmd.Stdout, cmd.Stderr
	// Killing the CLI would leave the container running: remove it.
	out.Cancel = func() error {
		rm := exec.Command(docker, "rm", "--force", name)
		rm.Env = out.Env
		_ = rm.Run()
		return out.Process.Kill()
	}
	out.WaitDelay = 30 * time.Second
	return out, nil
}

// FindSandbox sets up the sandbox of a control plane or agent running in a
// container: it inspects its own container (hostname = container ID) for
// its image and the volume mounted over workDir.
func FindSandbox(ctx context.Context, run func(ctx context.Context, args ...string) (string, error), workDir, network, memory string, cpus float64) (*Sandbox, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, "inspect", "--type", "container", "--format", "{{json .}}", host)
	if err != nil {
		return nil, fmt.Errorf("sandbox: inspect this container (%s): %w", host, err)
	}
	var c struct {
		Image  string
		Mounts []struct{ Type, Name, Destination string }
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		return nil, fmt.Errorf("sandbox: inspect this container: %w", err)
	}
	for _, m := range c.Mounts {
		rel, err := filepath.Rel(m.Destination, workDir)
		if m.Type == "volume" && err == nil && !strings.HasPrefix(rel, "..") {
			return &Sandbox{Image: c.Image, Volume: m.Name, Root: m.Destination,
				Network: network, Memory: memory, CPUs: cpus}, nil
		}
	}
	return nil, fmt.Errorf("sandbox: no volume of this container holds %s", workDir)
}
