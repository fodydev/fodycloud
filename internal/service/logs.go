// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/deployer"
)

// MaxLogBytes caps logs returned to clients.
const MaxLogBytes = 64 << 10

// BuildLog returns a deployment's log (its last MaxLogBytes, without
// terminal escapes) and the offset at its end, from which a live stream
// continues it (FollowBuildLog).
func (s *Service) BuildLog(ctx context.Context, u *auth.User, name string, id int64) (string, int64, error) {
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return "", 0, err
	}
	var log string
	var size int64
	err = s.DB.QueryRow(ctx, `SELECT log, log_size FROM deployments WHERE app_id=$1 AND id=$2`, a.ID, id).Scan(&log, &size)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, ErrNotFound
	}
	return tailBytes(log, MaxLogBytes), size, err
}

// RuntimeLogs returns the last lines printed by the running app.
func (s *Service) RuntimeLogs(ctx context.Context, u *auth.User, name string, tail int) (string, error) {
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return "", err
	}
	if tail <= 0 || tail > 1000 {
		tail = 200
	}
	out, err := s.rt(ctx, a.Name).Logs(ctx, a.Name, tail)
	return tailBytes(out, MaxLogBytes), err
}

// KeptRuntimeTails is how many replaced versions of an app keep their last
// output: deployments are never pruned, so older ones are emptied.
const KeptRuntimeTails = 3

// SaveRuntimeTails stores the last output of the versions a deploy
// replaced (deployer.Deploy) on their deployments, then empties the tails
// of the app's older versions. A deployment of another app is ignored: the
// ID comes from a container label.
func (s *Service) SaveRuntimeTails(ctx context.Context, appID int64, replaced []deployer.Replaced) error {
	for _, r := range replaced {
		if _, err := s.DB.Exec(ctx, `UPDATE deployments SET runtime_log_tail=$3 WHERE app_id=$1 AND id=$2`,
			appID, r.DeploymentID, StripANSI(r.Log)); err != nil {
			return err
		}
	}
	_, err := s.DB.Exec(ctx, `UPDATE deployments SET runtime_log_tail='' WHERE app_id=$1 AND runtime_log_tail <> ''
		AND id NOT IN (SELECT id FROM deployments WHERE app_id=$1 AND runtime_log_tail <> '' ORDER BY id DESC LIMIT $2)`,
		appID, KeptRuntimeTails)
	return err
}

// RuntimeTail returns what a deployment's version printed last before a
// later one replaced it ("" if it wasn't replaced, or too long ago).
func (s *Service) RuntimeTail(ctx context.Context, u *auth.User, name string, id int64) (string, error) {
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return "", err
	}
	var log string
	err = s.DB.QueryRow(ctx, `SELECT runtime_log_tail FROM deployments WHERE app_id=$1 AND id=$2`, a.ID, id).Scan(&log)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return log, err
}

// PreviousRuntimeLog returns the last output of the app's most recently
// replaced version, and its deployment (0 and "" when there is none).
func (s *Service) PreviousRuntimeLog(ctx context.Context, u *auth.User, name string) (int64, string, error) {
	a, err := s.GetApp(ctx, u, name)
	if err != nil {
		return 0, "", err
	}
	var id int64
	var log string
	err = s.DB.QueryRow(ctx, `SELECT id, runtime_log_tail FROM deployments WHERE app_id=$1 AND runtime_log_tail <> ''
		ORDER BY id DESC LIMIT 1`, a.ID).Scan(&id, &log)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", nil
	}
	return id, log, err
}

// tailBytes keeps the end of a log, without terminal escape sequences
// (colours from npm, Vite, BuildKit…), which would show up as garbage.
func tailBytes(s string, n int) string {
	s = StripANSI(s)
	if len(s) <= n {
		return s
	}
	return "…(truncated)…\n" + s[len(s)-n:]
}

// ansiSeq matches CSI sequences (colours, cursor moves) and OSC sequences
// (titles, hyperlinks) emitted by build tools.
var ansiSeq = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

// StripANSI removes terminal escape sequences from a log.
func StripANSI(s string) string {
	if !strings.Contains(s, "\x1b") {
		return s
	}
	return ansiSeq.ReplaceAllString(s, "")
}
