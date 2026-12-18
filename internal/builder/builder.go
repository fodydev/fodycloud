// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package builder turns a public Git repository into a Docker image with
// Railpack, inside a resource-limited buildx builder on an isolated network.
package builder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/fodydev/fodycloud/internal/dockercli"
	"github.com/fodydev/fodycloud/internal/repo"
	"github.com/fodydev/fodycloud/internal/stacks"
)

// Builder builds application images.
type Builder struct {
	Docker        *dockercli.Docker
	Git           *repo.Git
	Name          string // buildx builder name
	Daemon        string // the BuildKit container (compose service buildkitd)
	Frontend      string // Railpack BuildKit frontend image
	WorkDir       string
	MaxRepoSizeMB int64
	RailpackBin   string
	// Sandbox runs git and railpack on the student's repository in a
	// throwaway container (sandbox.go); nil runs them here (tests, local
	// development).
	Sandbox *Sandbox
}

// run runs cmd, which reads or writes the job folder dir, in the sandbox.
func (b *Builder) run(ctx context.Context, dir string, cmd *exec.Cmd) error {
	c, err := b.Sandbox.Wrap(ctx, dir, cmd)
	if err != nil {
		return err
	}
	return c.Run()
}

// Spec describes one build.
type Spec struct {
	AppID        int64
	AppName      string
	DeploymentID int64
	Repo         repo.Repo
	Branch       string
	// Commit, when set, is built instead of the branch's head: a move
	// rebuilds the exact commit the app runs.
	Commit string `json:",omitempty"`
	// Stack is the stack the student confirmed (for Build), or a starting
	// point for Detect (only RootDir is used).
	Stack stacks.Stack
	// Env is available to the build steps (as BuildKit secrets) and baked
	// nowhere into the image; the deployer sets it again at runtime.
	Env map[string]string
}

// ErrNoStartCommand means Railpack could not figure out how to start the app.
// ErrAnalysisOffline: Railpack couldn't reach the internet to fetch what it
// needs (the versions of a language, its tools), so finding nothing says
// nothing about the repository.
var ErrAnalysisOffline = errors.New("the analysis couldn't download the tools it needs (network error)")

// OfflineMessage is the detection's message for ErrAnalysisOffline.
const OfflineMessage = "The analysis couldn't download the tools it needs (a network problem on our side). " +
	"Try again in a few minutes with Analyse again, or choose your stack below."

// networkFailure reports whether Railpack's output shows a network error or
// timeout (from Go's HTTP client or from mise's) rather than a repository it
// doesn't recognise.
func networkFailure(out string) bool {
	for _, s := range []string{
		"dial tcp", "i/o timeout", "context deadline exceeded", "TLS handshake timeout",
		"no such host", "connection refused", "connection reset", "Client.Timeout",
		"error sending request", "dns error", "network is unreachable",
	} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

var ErrNoStartCommand = errors.New("could not detect how to start this app. " +
	"Change the app's stack and set a run command that starts a server listening on $PORT " +
	"(for example: gunicorn --bind 0.0.0.0:$PORT app:app, or node server.js)")

// ConfigFile is FodyCloud's Railpack config, written into the clone when a
// stack is chosen (it takes precedence over a railpack.json in the repository).
const ConfigFile = ".fodycloud-railpack.json"

// PrepareArgs returns the `railpack prepare` arguments for a build with the
// given stack options. App env vars are passed by name (values become build
// secrets); Railpack configuration variables come from the stack.
func PrepareArgs(src, planFile, infoFile string, o stacks.Options, appEnv map[string]string) []string {
	args := []string{"prepare", src, "--plan-out", planFile, "--info-out", infoFile}
	if o.RequireStart {
		// Never build an image that cannot start (it would only restart-loop).
		args = append(args, "--error-missing-start")
	}
	if o.Config != nil {
		args = append(args, "--config-file", ConfigFile)
	}
	if o.BuildCommand != "" {
		args = append(args, "--build-cmd", o.BuildCommand)
	}
	if o.StartCommand != "" {
		args = append(args, "--start-cmd", o.StartCommand)
	}
	env := BuildEnv(o, appEnv)
	for _, k := range sortedKeys(env) {
		// Only the names end up in the plan; values are passed as secrets.
		args = append(args, "--env", k+"="+env[k])
	}
	return args
}

// BuildEnv merges the stack's Railpack variables into the app's env vars
// (the stack wins). Railpack turns every --env variable into a build secret,
// so this same map must also be given to buildx (SecretArgs).
func BuildEnv(o stacks.Options, appEnv map[string]string) map[string]string {
	env := make(map[string]string, len(appEnv)+len(o.Env))
	for k, v := range appEnv {
		env[k] = v
	}
	for k, v := range o.Env {
		env[k] = v
	}
	return env
}

// SecretArgs returns the buildx --secret flags, the environment that carries
// their values (prefixed so a variable named PATH or DOCKER_HOST cannot affect
// the docker CLI itself) and the secrets-hash that invalidates cached layers
// when a value changes.
func SecretArgs(env map[string]string) (args, cliEnv []string, hash string) {
	h := sha256.New()
	for _, k := range sortedKeys(env) {
		args = append(args, "--secret", "id="+k+",env=FCSECRET_"+k)
		cliEnv = append(cliEnv, "FCSECRET_"+k+"="+env[k])
		fmt.Fprintf(h, "%s=%s\n", k, env[k])
	}
	return args, cliEnv, hex.EncodeToString(h.Sum(nil))
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// EnsureBuilder points the buildx builder at the BuildKit daemon: rootless
// BuildKit in its own container (compose service buildkitd: unprivileged,
// limited, on the build network), reached with `docker exec` (the remote
// driver's docker-container:// address). buildx's docker-container driver
// isn't used: it always starts BuildKit privileged. A builder of another
// driver (an older install) is replaced.
func (b *Builder) EnsureBuilder(ctx context.Context) error {
	endpoint := "docker-container://" + b.Daemon
	if out, err := b.Docker.Run(ctx, "buildx", "inspect", b.Name); err == nil {
		if builderUses(out, endpoint) {
			return nil
		}
		if _, err := b.Docker.Run(ctx, "buildx", "rm", "--force", b.Name); err != nil {
			return err
		}
	}
	_, err := b.Docker.Run(ctx, "buildx", "create", "--name", b.Name, "--driver", "remote", endpoint)
	return err
}

// builderUses reports whether `buildx inspect` shows a remote builder at
// endpoint.
func builderUses(inspect, endpoint string) bool {
	var remote, at bool
	for line := range strings.Lines(inspect) {
		k, v, _ := strings.Cut(line, ":")
		switch k, v = strings.TrimSpace(k), strings.TrimSpace(v); k {
		case "Driver":
			remote = remote || v == "remote"
		case "Endpoint":
			at = at || v == endpoint
		}
	}
	return remote && at
}

// checkout shallow-clones the branch into dir/src, records the commit and
// enforces the size limit.
func (b *Builder) checkout(ctx context.Context, s Spec, dir string, log io.Writer) (src, commit string, err error) {
	if err := os.RemoveAll(dir); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	if err := b.Sandbox.Prepare(dir); err != nil {
		return "", "", err
	}
	src = filepath.Join(dir, "src")
	if s.Commit != "" {
		if err := b.fetchCommit(ctx, s, dir, src, log); err != nil {
			return "", "", err
		}
	} else {
		fmt.Fprintf(log, "==> Cloning %s (branch %s)\n", s.Repo.CloneURL, s.Branch)
		clone := b.Git.Command(ctx, "clone", "--depth", "1", "--single-branch", "--no-tags",
			"--branch", s.Branch, "--", s.Repo.CloneURL, src)
		clone.Stdout, clone.Stderr = log, log
		if err := b.run(ctx, dir, clone); err != nil {
			return "", "", fmt.Errorf("git clone failed: %w", err)
		}
	}
	var out bytes.Buffer
	head := b.Git.Command(ctx, "-C", src, "rev-parse", "HEAD")
	head.Stdout = &out
	if err := b.run(ctx, dir, head); err != nil {
		return "", "", fmt.Errorf("git rev-parse: %w", err)
	}
	commit = strings.TrimSpace(out.String())
	if !commitSHA.MatchString(commit) {
		return "", "", fmt.Errorf("git rev-parse: unexpected output %q", commit)
	}
	fmt.Fprintf(log, "    commit %s\n", commit)
	os.RemoveAll(filepath.Join(src, ".git"))
	size, err := dirSize(src)
	if err != nil {
		return "", commit, err
	}
	if max := b.MaxRepoSizeMB << 20; size > max {
		return "", commit, fmt.Errorf("repository is %d MB, the limit is %d MB", size>>20, b.MaxRepoSizeMB)
	}
	return src, commit, nil
}

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// ErrCommitGone means the commit to rebuild is no longer in the repository
// (the branch was force-pushed, or the repository rewritten).
var ErrCommitGone = errors.New("the commit the app runs is no longer in the repository: deploy the app again, then move it")

// fetchCommit fetches one commit (GitHub, GitLab and Codeberg serve any
// reachable commit by its ID) into src.
func (b *Builder) fetchCommit(ctx context.Context, s Spec, dir, src string, log io.Writer) error {
	if !commitSHA.MatchString(s.Commit) {
		return fmt.Errorf("invalid commit %q", s.Commit)
	}
	fmt.Fprintf(log, "==> Fetching %s (commit %s)\n", s.Repo.CloneURL, s.Commit)
	git := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := b.Git.Command(ctx, args...)
		cmd.Stdout, cmd.Stderr = io.MultiWriter(log, &out), io.MultiWriter(log, &out)
		err := b.run(ctx, dir, cmd)
		return out.String(), err
	}
	if _, err := git("init", "--quiet", src); err != nil {
		return fmt.Errorf("git init failed: %w", err)
	}
	if out, err := git("-C", src, "fetch", "--depth", "1", "--no-tags", "--", s.Repo.CloneURL, s.Commit); err != nil {
		if commitMissing(out) {
			return ErrCommitGone
		}
		// The forge unreachable, or the repository gone or private: retrying
		// later may work, deploying again won't help.
		return fmt.Errorf("could not fetch commit %s from %s: %s", s.Commit, s.Repo.CloneURL, lastLine(out, err))
	}
	if _, err := git("-C", src, "checkout", "--quiet", "FETCH_HEAD"); err != nil {
		return fmt.Errorf("git checkout failed: %w", err)
	}
	return nil
}

// commitMissing reports whether git's fetch output says the server doesn't
// have the commit (GitHub, GitLab and Forgejo answer "not our ref").
func commitMissing(out string) bool {
	for _, s := range []string{"not our ref", "couldn't find remote ref", "no such remote ref", "unadvertised object"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

// lastLine is the last non-empty line of a command's output, or its error.
func lastLine(out string, err error) string {
	if lines := strings.Split(strings.TrimSpace(out), "\n"); lines[len(lines)-1] != "" {
		return lines[len(lines)-1]
	}
	return err.Error()
}

func (b *Builder) prepare(ctx context.Context, dir, src string, o stacks.Options, appEnv map[string]string, log io.Writer) (planFile, infoFile, out string, err error) {
	planFile, infoFile = filepath.Join(dir, "railpack-plan.json"), filepath.Join(dir, "railpack-info.json")
	if o.Config != nil {
		if err := writeInRepo(src, ConfigFile, o.Config); err != nil {
			return "", "", "", err
		}
	}
	var buf bytes.Buffer
	prep := exec.CommandContext(ctx, b.railpack(), PrepareArgs(src, planFile, infoFile, o, appEnv)...)
	prep.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}
	prep.Stdout, prep.Stderr = io.MultiWriter(log, &buf), io.MultiWriter(log, &buf)
	err = b.run(ctx, dir, prep)
	return planFile, infoFile, buf.String(), err
}

// writeInRepo writes a file into the student's repository: whatever the
// repository has at that name (a symbolic link to a file of the control
// plane, for instance) is replaced, never followed.
func writeInRepo(src, name string, data []byte) error {
	root, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(name); err != nil {
		return err
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Detect analyses the repository without building it: it returns what
// Railpack recognises, mapped to the FodyCloud catalog, for the student to
// review. It starts in s.Stack.RootDir (the repository root by default); if
// nothing is found there, it tries the most likely subfolders (monorepos,
// apps in frontend/ or app/…) and suggests the first one that works. A
// repository Railpack can't plan is not an error: the detection then says
// nothing was found. A Railpack that couldn't reach the network is one:
// ErrAnalysisOffline, with a detection that says so.
func (b *Builder) Detect(ctx context.Context, s Spec, log io.Writer) (stacks.Detection, error) {
	dir := filepath.Join(b.WorkDir, fmt.Sprintf("detect-%d", s.DeploymentID))
	defer os.RemoveAll(dir)
	src, _, err := b.checkout(ctx, s, dir, log)
	if err != nil {
		return stacks.Detection{Message: "The repository could not be fetched: " + err.Error()}, err
	}
	analyse := func(rel string) (stacks.Detection, error) {
		work, err := WorkingDir(src, rel)
		if err != nil {
			return stacks.Detection{}, err
		}
		fmt.Fprintf(log, "==> Analysing %s (Railpack)\n", folderName(rel))
		planFile, infoFile, out, perr := b.prepare(ctx, dir, work, stacks.Options{}, nil, log)
		if perr != nil && networkFailure(out) {
			return stacks.Detection{}, ErrAnalysisOffline
		}
		info, _ := os.ReadFile(infoFile)
		plan, _ := os.ReadFile(planFile)
		os.Remove(infoFile)
		os.Remove(planFile)
		// os.Root: hints are read from the clone only, never through a
		// symbolic link pointing outside it.
		var files fs.FS
		if root, err := os.OpenRoot(work); err == nil {
			defer root.Close()
			files = root.FS()
		}
		return stacks.Detect(info, plan, files), nil
	}
	d, err := analyse(s.Stack.RootDir)
	if errors.Is(err, ErrAnalysisOffline) {
		// A failure, not a result: the subfolders would fail the same way.
		d = stacks.Detection{Message: OfflineMessage}
		fmt.Fprintf(log, "==> %s\n", d.Message)
		return d, err
	}
	if err != nil {
		d = stacks.Detection{Message: err.Error()}
		fmt.Fprintf(log, "==> %s\n", d.Message)
		return d, nil
	}
	if !d.Detected && s.Stack.RootDir == "" {
		for _, rel := range Candidates(src, 4) {
			sub, err := analyse(rel)
			if errors.Is(err, ErrAnalysisOffline) {
				d = stacks.Detection{Message: OfflineMessage}
				fmt.Fprintf(log, "==> %s\n", d.Message)
				return d, err
			}
			if err == nil && sub.Detected {
				sub.Suggested.RootDir = rel
				sub.RootDir = rel
				sub.Message = fmt.Sprintf("Nothing to build at the repository root, but the folder %s/ looks like %s. Check it below, change it if it's wrong, then deploy.",
					rel, stacks.Label(*sub.Suggested))
				d = sub
				break
			}
		}
	}
	if d.Suggested != nil && s.Stack.RootDir != "" {
		d.Suggested.RootDir = s.Stack.RootDir
		d.RootDir = s.Stack.RootDir
	}
	fmt.Fprintf(log, "==> %s\n", d.Message)
	return d, nil
}

func folderName(rel string) string {
	if rel == "" {
		return "the repository root"
	}
	return "the folder " + rel + "/"
}

// WorkingDir resolves a validated relative folder inside the clone. Symlinks
// are resolved first, so a repository can't point the build outside itself.
func WorkingDir(src, rel string) (string, error) {
	if rel == "" {
		return src, nil
	}
	root, err := filepath.EvalSymlinks(src)
	if err != nil {
		return "", err
	}
	p, err := filepath.EvalSymlinks(filepath.Join(src, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("the working directory %s/ does not exist in this branch", rel)
	}
	if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", fmt.Errorf("the working directory %s/ points outside the repository", rel)
	}
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("the working directory %s/ is not a folder", rel)
	}
	return p, nil
}

// projectMarkers are files that make a folder worth analysing.
var projectMarkers = []string{"package.json", "requirements.txt", "pyproject.toml", "Pipfile", "manage.py", "index.html",
	"composer.json", "index.php", "go.mod", "pom.xml", "build.gradle", "build.gradle.kts"}

// Candidates lists up to max subfolders (two levels deep, shallowest first)
// that contain a project file, skipping dependencies and hidden folders.
func Candidates(src string, max int) []string {
	var found []string
	for depth := 1; depth <= 2 && len(found) < max; depth++ {
		var level []string
		filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error { //nolint:errcheck
			if err != nil || !d.IsDir() || p == src {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "venv" || name == "__pycache__" {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(src, p)
			n := strings.Count(rel, string(filepath.Separator)) + 1
			if n > depth {
				return filepath.SkipDir
			}
			if n == depth {
				for _, m := range projectMarkers {
					if fi, err := os.Lstat(filepath.Join(p, m)); err == nil && fi.Mode().IsRegular() {
						level = append(level, filepath.ToSlash(rel))
						break
					}
				}
			}
			return nil
		})
		sort.Strings(level)
		found = append(found, level...)
	}
	if len(found) > max {
		found = found[:max]
	}
	return found
}

// Build clones the repository, plans it with Railpack using the confirmed
// stack and builds the image. It returns the image and the commit built.
func (b *Builder) Build(ctx context.Context, s Spec, log io.Writer) (image, commit string, err error) {
	dir := filepath.Join(b.WorkDir, fmt.Sprintf("deploy-%d", s.DeploymentID))
	defer os.RemoveAll(dir)
	repoDir, commit, err := b.checkout(ctx, s, dir, log)
	if err != nil {
		return "", commit, err
	}
	src, err := WorkingDir(repoDir, s.Stack.RootDir)
	if err != nil {
		return "", commit, err
	}
	if s.Stack.RootDir != "" {
		fmt.Fprintf(log, "==> Working directory: %s/\n", s.Stack.RootDir)
	}
	if s.Stack.Language == "" {
		return "", commit, errors.New("the app's stack isn't confirmed yet")
	}
	o := s.Stack.Railpack()
	fmt.Fprintf(log, "==> Preparing build (Railpack): %s / %s", s.Stack.Language, s.Stack.Framework)
	if s.Stack.Version != "" {
		fmt.Fprintf(log, " %s", s.Stack.Version)
	}
	fmt.Fprintf(log, "\n    build: %s\n    run:   %s\n", orNone(o.BuildCommand), orStatic(o.StartCommand, s.Stack.PublishDir))
	planFile, infoFile, out, err := b.prepare(ctx, dir, src, o, s.Env, log)
	if err != nil {
		writeInfoLogs(infoFile, log)
		if strings.Contains(strings.ToLower(out), "start command") {
			return "", commit, ErrNoStartCommand
		}
		return "", commit, errors.New("could not prepare the build for this repository (see build log); check the app's stack")
	}

	image = fmt.Sprintf("fodycloud/app-%s:%d", s.AppName, s.DeploymentID)
	fmt.Fprintf(log, "==> Building image %s\n", image)
	if len(s.Env) > 0 {
		fmt.Fprintf(log, "    %d environment variable(s) available to the build\n", len(s.Env))
	}
	secretArgs, secretEnv, secretsHash := SecretArgs(BuildEnv(o, s.Env))
	args := []string{"buildx", "build",
		"--builder", b.Name,
		"--progress", "plain",
		"--build-arg", "BUILDKIT_SYNTAX=" + b.Frontend,
		// Isolate Railpack mount caches per app (multi-tenant builder).
		"--build-arg", fmt.Sprintf("cache-key=app-%d", s.AppID),
		"--label", "fodycloud.app=" + s.AppName,
		"--label", fmt.Sprintf("fodycloud.deployment=%d", s.DeploymentID),
		"--build-arg", "secrets-hash=" + secretsHash,
		"--file", planFile,
		"--tag", image,
		"--load",
	}
	args = append(append(args, secretArgs...), src)
	err = b.Docker.StreamEnv(ctx, log, secretEnv, args...)
	if err != nil {
		return "", commit, fmt.Errorf("image build failed: %w", err)
	}
	return image, commit, nil
}

func orStatic(start, dir string) string {
	if start != "" {
		return start
	}
	return "serve the static files in " + dir
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func (b *Builder) railpack() string {
	if b.RailpackBin != "" {
		return b.RailpackBin
	}
	return "railpack"
}

func writeInfoLogs(path string, w io.Writer) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var info struct {
		Logs []struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		} `json:"logs"`
	}
	if json.Unmarshal(raw, &info) == nil {
		for _, l := range info.Logs {
			fmt.Fprintf(w, "    [%s] %s\n", l.Level, l.Msg)
		}
	}
}

func dirSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}
