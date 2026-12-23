// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package builder

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/repo"
	"github.com/fodydev/fodycloud/internal/stacks"
)

func TestPrepareArgsStack(t *testing.T) {
	st := stacks.Stack{Language: "python", Framework: "fastapi", Version: "3.12"}
	st.Normalize() //nolint:errcheck
	args := strings.Join(PrepareArgs("/src", "/p.json", "/i.json", st.Railpack(), map[string]string{"B": "2", "A": "1"}), " ")
	for _, want := range []string{"--config-file " + ConfigFile, "--build-cmd pip install uvicorn", "--start-cmd uvicorn main:app --host 0.0.0.0 --port $PORT",
		"--env A=1 --env B=2", "--error-missing-start"} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q missing %q", args, want)
		}
	}
}

func TestPrepareArgsStatic(t *testing.T) {
	st := stacks.Stack{Language: "static", Framework: "static", PublishDir: "public"}
	st.Normalize() //nolint:errcheck
	args := strings.Join(PrepareArgs("/src", "/p.json", "/i.json", st.Railpack(), nil), " ")
	if strings.Contains(args, "--error-missing-start") || strings.Contains(args, "--start-cmd") {
		t.Errorf("static sites have no start command: %q", args)
	}
	if !strings.Contains(args, "--env RAILPACK_STATIC_FILE_ROOT=public") {
		t.Errorf("publish dir not passed: %q", args)
	}
}

func TestSecretArgs(t *testing.T) {
	args, env, hash := SecretArgs(map[string]string{"PATH": "/evil", "TOKEN": "s3cret"})
	if !slices.Equal(args, []string{"--secret", "id=PATH,env=FCSECRET_PATH", "--secret", "id=TOKEN,env=FCSECRET_TOKEN"}) {
		t.Errorf("args = %v", args)
	}
	// Values travel under a prefix so they can never override the docker CLI's own PATH/DOCKER_HOST.
	if !slices.Equal(env, []string{"FCSECRET_PATH=/evil", "FCSECRET_TOKEN=s3cret"}) {
		t.Errorf("env = %v", env)
	}
	_, _, hash2 := SecretArgs(map[string]string{"PATH": "/evil", "TOKEN": "changed"})
	if hash == hash2 || len(hash) != 64 {
		t.Error("secrets-hash must change when a value changes")
	}
	if _, _, h := SecretArgs(nil); h == "" {
		t.Error("empty env must still produce a hash")
	}
}

func TestStaticEnvIsAlsoASecret(t *testing.T) {
	// Railpack declares every --env variable as a build secret: buildx must get them all.
	st := stacks.Stack{Language: "static", Framework: "static", PublishDir: "public"}
	st.Normalize() //nolint:errcheck
	o := st.Railpack()
	args, cliEnv, _ := SecretArgs(BuildEnv(o, map[string]string{"FOO": "bar", "RAILPACK_STATIC_FILE_ROOT": "student"}))
	joined := strings.Join(args, " ")
	for _, want := range []string{"id=RAILPACK_STATIC_FILE_ROOT,env=FCSECRET_RAILPACK_STATIC_FILE_ROOT", "id=FOO,env=FCSECRET_FOO"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing secret %q in %q", want, joined)
		}
	}
	if !slices.Contains(cliEnv, "FCSECRET_RAILPACK_STATIC_FILE_ROOT=public") {
		t.Errorf("the stack's publish dir must win: %v", cliEnv)
	}
	prep := strings.Join(PrepareArgs("/s", "/p", "/i", o, map[string]string{"RAILPACK_STATIC_FILE_ROOT": "student"}), " ")
	if strings.Count(prep, "RAILPACK_STATIC_FILE_ROOT") != 1 {
		t.Errorf("duplicate --env: %q", prep)
	}
}

func TestWorkingDir(t *testing.T) {
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "kaat.cm", "src"), 0o755)  //nolint:errcheck
	os.WriteFile(filepath.Join(src, "README.md"), nil, 0o644) //nolint:errcheck
	os.Symlink("/etc", filepath.Join(src, "escape"))          //nolint:errcheck
	os.Symlink("kaat.cm", filepath.Join(src, "alias"))        //nolint:errcheck
	if p, err := WorkingDir(src, "kaat.cm"); err != nil || !strings.HasSuffix(p, "kaat.cm") {
		t.Errorf("subfolder: %q %v", p, err)
	}
	if _, err := WorkingDir(src, "alias"); err != nil {
		t.Errorf("a symlink inside the repository is fine: %v", err)
	}
	for _, bad := range []string{"escape", "missing", "README.md"} {
		if _, err := WorkingDir(src, bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestCandidates(t *testing.T) {
	src := t.TempDir()
	touch := func(p string) {
		os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755)  //nolint:errcheck
		os.WriteFile(filepath.Join(src, p), []byte("{}"), 0o644) //nolint:errcheck
	}
	// kaat's layout: the app is in kaat.cm/, docs elsewhere.
	touch("README.md")
	touch("branding/README.md")
	touch("kaat.cm/package.json")
	touch("kaat.cm/node_modules/x/package.json")
	touch(".github/package.json")
	touch("apps/api/requirements.txt")
	touch("apps/web/index.html")
	got := Candidates(src, 4)
	want := []string{"kaat.cm", "apps/api", "apps/web"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if len(Candidates(src, 1)) != 1 {
		t.Error("max not applied")
	}
}

func TestCandidatesNewStacks(t *testing.T) {
	src := t.TempDir()
	for _, p := range []string{"api/go.mod", "site/composer.json", "complete/pom.xml", "legacy/build.gradle.kts", "vendor/x/composer.json"} {
		os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755) //nolint:errcheck
		os.WriteFile(filepath.Join(src, p), []byte("x"), 0o644) //nolint:errcheck
	}
	got := Candidates(src, 10)
	slices.Sort(got)
	if want := []string{"api", "complete", "legacy", "site"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNetworkFailure(t *testing.T) {
	// Railpack's output when it can't reach the internet (seen on the test
	// cluster, and with the image run with --network none).
	for _, out := range []string{
		`Error: failed to install mise: Get "https://github.com/jdx/mise/releases/download/v2026.10.14/mise-v2026.10.14-linux-x64-musl.tar.gz": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`,
		`Error: Get "https://github.com/...": dial tcp 140.82.121.3:443: i/o timeout`,
		"✖ Failed to get latest version for package `node` after trying versions: 22: failed to run mise command\n mise ERROR error sending request\n mise ERROR dns error",
	} {
		if !networkFailure(out) {
			t.Errorf("not seen as a network failure: %s", out)
		}
	}
	// Positive control: a repository Railpack doesn't recognise.
	for _, out := range []string{
		"✖ No providers matched. Railpack could not determine how to build the app.",
		"✖ Failed to read package.json: invalid character '}' looking for beginning of object key string",
		"",
	} {
		if networkFailure(out) {
			t.Errorf("seen as a network failure: %s", out)
		}
	}
}

// A move rebuilds one commit: only a full commit ID is fetched. A commit
// the forge no longer has says to deploy again; any other failure (the
// forge unreachable, a forbidden protocol: the git configuration allows
// HTTPS only) says what git said, since deploying again wouldn't help.
func TestFetchCommit(t *testing.T) {
	dir := t.TempDir()
	// A git whose fetch fails with the text of fetch-err, if any (real git
	// for the rest; Git.Command replaces the environment, hence a file).
	fake, errFile := filepath.Join(dir, "git"), filepath.Join(dir, "fetch-err")
	script := "#!/bin/sh\nfor a; do [ \"$a\" = fetch ] && [ -s " + errFile + " ] && { cat " + errFile + " >&2; exit 128; }; done\nexec git \"$@\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &Builder{Git: &repo.Git{Bin: fake}}
	s := Spec{Repo: repo.Repo{CloneURL: "file://" + dir}, Commit: "main; rm -rf /"}
	if err := b.fetchCommit(t.Context(), s, dir, filepath.Join(dir, "a"), io.Discard); err == nil || !strings.Contains(err.Error(), "invalid commit") {
		t.Errorf("a non-ID commit was fetched: %v", err)
	}
	s.Commit = strings.Repeat("ab", 20)
	for i, c := range []struct{ fetchErr, want string }{
		{"fatal: remote error: upload-pack: not our ref " + s.Commit, ErrCommitGone.Error()},
		{"fatal: unable to access 'https://github.com/a/b/': Could not resolve host: github.com", "Could not resolve host: github.com"},
		{"", "transport 'file' not allowed"}, // real git, refusing file://
	} {
		if err := os.WriteFile(errFile, []byte(c.fetchErr), 0o644); err != nil {
			t.Fatal(err)
		}
		err := b.fetchCommit(t.Context(), s, dir, filepath.Join(dir, fmt.Sprint("c", i)), io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("fetch failing with %q = %v, want %q", c.fetchErr, err, c.want)
		}
		if c.want != ErrCommitGone.Error() && errors.Is(err, ErrCommitGone) {
			t.Errorf("fetch failing with %q says the commit is gone", c.fetchErr)
		}
	}
}

func TestBuilderUses(t *testing.T) {
	const ep = "docker-container://fodycloud-buildkitd"
	remote := "Name:          fodycloud-builder\nDriver:        remote\nLast Activity: 2026-12-18\n\nNodes:\nName:     fodycloud-builder0\nEndpoint: docker-container://fodycloud-buildkitd\nStatus:   running\n"
	old := "Name:          fodycloud-builder\nDriver:        docker-container\n\nNodes:\nName:     fodycloud-builder0\nEndpoint: unix:///var/run/docker.sock\n"
	if !builderUses(remote, ep) {
		t.Error("the remote builder isn't recognised")
	}
	if builderUses(old, ep) || builderUses(remote, "docker-container://other") {
		t.Error("another builder was taken for the remote one")
	}
}
