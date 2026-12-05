// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/jackc/pgx/v5"
)

// Announcing new versions of the policies.
//
// The terms promise to announce significant changes by email and in the
// dashboard LegalNotice before they apply. The first time a control plane
// runs with a new LegalVersion, it records the announcement: effective
// LegalNotice later when students had accepted an earlier version, at once
// otherwise (a new platform has no one to tell). Each platform counts from
// its own upgrade, so the date never lies in the past. Students are then
// emailed in batches (policyMailBatch a minute, leaving room in the outbox
// for other email), and the dashboard shows a banner until they click
// "Got it" (AcknowledgePolicies, which records the version).

// LegalNotice is how long before they apply new policies are announced.
const LegalNotice = 30 * 24 * time.Hour

// policyMailBatch is how many students are emailed per run.
const policyMailBatch = 50

// PolicyEvery is how often RunPolicyNotices runs.
const PolicyEvery = time.Minute

// PolicyUpdate is the announcement of the policies' current version.
type PolicyUpdate struct {
	Version       string
	AnnouncedAt   time.Time
	EffectiveAt   time.Time
	Pending       bool // not yet in effect
	Announced     bool // students had to be told (false on a new platform)
	EffectiveDate string
}

func newPolicyUpdate(version string, announced, effective, now time.Time) *PolicyUpdate {
	return &PolicyUpdate{Version: version, AnnouncedAt: announced, EffectiveAt: effective,
		Pending: now.Before(effective), Announced: effective.After(announced),
		EffectiveDate: effective.UTC().Format("2 January 2006")}
}

// RunPolicyNotices announces the current policies every `every`.
func (s *Service) RunPolicyNotices(ctx context.Context, every time.Duration) {
	for {
		if n, err := s.AnnouncePolicies(ctx); err != nil && ctx.Err() == nil {
			s.Log.Error("policy notices", "err", err)
		} else if n > 0 {
			s.Log.Info("policy notices emailed", "version", s.LegalVersion, "students", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// AnnouncePolicies records the current version's announcement if needed,
// and emails the next batch of students; it returns how many.
func (s *Service) AnnouncePolicies(ctx context.Context) (int, error) {
	if s.LegalVersion == "" {
		return 0, nil
	}
	p, err := s.ensurePolicyUpdate(ctx)
	if err != nil || !p.Announced {
		return 0, err
	}
	// Banned students and unconfirmed addresses (when confirmation is
	// required: they may not be the student's) aren't emailed.
	rows, err := s.DB.Query(ctx, `UPDATE users SET policy_mailed_version=$1
		WHERE id IN (SELECT id FROM users
			WHERE terms_version <> $1 AND policy_mailed_version <> $1 AND banned_at IS NULL
			  AND (email_verified_at IS NOT NULL OR NOT $2)
			ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED)
		RETURNING email`, s.LegalVersion, s.RequireVerification, policyMailBatch)
	if err != nil {
		return 0, err
	}
	emails, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, e := range emails {
		s.mail(ctx, e, "policy-update", map[string]any{"Date": p.EffectiveDate, "Pending": p.Pending,
			"Changes": s.HomeURL + "/legal/changes", "Terms": s.HomeURL + "/legal/terms", "Privacy": s.HomeURL + "/legal/privacy"})
	}
	return len(emails), nil
}

// ensurePolicyUpdate returns the current version's announcement, recording
// it the first time.
func (s *Service) ensurePolicyUpdate(ctx context.Context) (*PolicyUpdate, error) {
	if p, err := s.PolicyUpdate(ctx); err != nil || p != nil {
		return p, err
	}
	now := s.now()
	// Students who accepted another version (or none: accounts created by
	// the CLI) are told LegalNotice ahead.
	if _, err := s.DB.Exec(ctx, `INSERT INTO legal_announcements (version, announced_at, effective_at)
		SELECT $1, $2::timestamptz, CASE WHEN EXISTS (SELECT 1 FROM users WHERE terms_version <> $1) THEN $3::timestamptz ELSE $2::timestamptz END
		ON CONFLICT (version) DO NOTHING`, s.LegalVersion, now, now.Add(LegalNotice)); err != nil {
		return nil, err
	}
	p, err := s.PolicyUpdate(ctx)
	if err == nil && p == nil {
		err = errors.New("policy announcement not recorded")
	}
	if err == nil {
		s.Log.Info("policies announced", "version", p.Version, "effective", p.EffectiveAt)
	}
	return p, err
}

// PolicyUpdate returns the current version's announcement (nil: not yet
// recorded, the first run of RunPolicyNotices does it).
func (s *Service) PolicyUpdate(ctx context.Context) (*PolicyUpdate, error) {
	if s.LegalVersion == "" {
		return nil, nil
	}
	var announced, effective time.Time
	err := s.DB.QueryRow(ctx, `SELECT announced_at, effective_at FROM legal_announcements WHERE version=$1`, s.LegalVersion).
		Scan(&announced, &effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return newPolicyUpdate(s.LegalVersion, announced, effective, s.now()), nil
}

// PolicyNotice returns the announcement the student hasn't acknowledged
// yet, or nil.
func (s *Service) PolicyNotice(ctx context.Context, u *auth.User) (*PolicyUpdate, error) {
	if u == nil || s.LegalVersion == "" {
		return nil, nil
	}
	var announced, effective time.Time
	err := s.DB.QueryRow(ctx, `SELECT a.announced_at, a.effective_at FROM legal_announcements a, users u
		WHERE a.version=$1 AND u.id=$2 AND u.terms_version <> $1 AND a.effective_at > a.announced_at`, s.LegalVersion, u.ID).
		Scan(&announced, &effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return newPolicyUpdate(s.LegalVersion, announced, effective, s.now()), nil
}

// AcknowledgePolicies records that the student read the announcement of
// the current policies ("Got it"), which hides it.
func (s *Service) AcknowledgePolicies(ctx context.Context, a *auth.Store, u *auth.User) error {
	if u == nil {
		return ErrForbidden
	}
	return a.AcceptTerms(ctx, u.ID, s.LegalVersion)
}
