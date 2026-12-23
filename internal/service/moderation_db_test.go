// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"strings"
	"testing"
)

// A repository banned after a job was queued is refused when the job runs:
// builds, analyses and moves all get it through JobRepo.
func TestJobRepoRefusesBannedRepositoriesDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	j := &Job{RepoURL: "https://github.com/octocat/Spoon-Knife"}
	if r, err := s.JobRepo(ctx, j); err != nil || r.CloneURL != "https://github.com/octocat/Spoon-Knife.git" {
		t.Fatalf("an allowed repository: %+v, %v", r, err)
	}
	mustExec(t, s, `INSERT INTO banned_repos(repo_url) VALUES ('https://github.com/octocat/Spoon-Knife.git')`)
	if _, err := s.JobRepo(ctx, j); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("a banned repository: %v", err)
	}
}
