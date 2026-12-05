// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
)

// sentMail records the emails a test queues.
type sentMail struct {
	mu   sync.Mutex
	list []mailSent
}

type mailSent struct {
	To, Template string
	Data         any
}

func (m *sentMail) Template(_ context.Context, to, name string, data any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.list = append(m.list, mailSent{to, name, data})
	return nil
}

func (m *sentMail) sent(template string) []mailSent {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []mailSent
	for _, x := range m.list {
		if x.Template == template {
			out = append(out, x)
		}
	}
	return out
}

// A new platform's policies apply at once, with nothing to announce.
func TestPoliciesOnANewPlatformDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	s.Log, s.LegalVersion = slog.New(slog.NewTextHandler(io.Discard, nil)), "v2"
	m := &sentMail{}
	s.Mail = m
	if n, err := s.AnnouncePolicies(ctx); err != nil || n != 0 {
		t.Fatalf("AnnouncePolicies = %d, %v", n, err)
	}
	p, err := s.PolicyUpdate(ctx)
	if err != nil || p == nil || p.Pending || p.Announced {
		t.Fatalf("a new platform's update: %+v, %v", p, err)
	}
	// Students who sign up later accept v2; an account the CLI created
	// (no version) gets no banner for a version never announced.
	mustExec(t, s, `INSERT INTO users(email, password_hash, terms_version) VALUES ('cli@test.internal', '', '')`)
	var id int64
	if err := s.DB.QueryRow(ctx, `SELECT id FROM users`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PolicyNotice(ctx, &auth.User{ID: id}); err != nil || n != nil {
		t.Errorf("a banner on a new platform: %+v, %v", n, err)
	}
	if _, err := s.AnnouncePolicies(ctx); err != nil || len(m.list) != 0 {
		t.Errorf("emails on a new platform: %v, %v", m.list, err)
	}
}

// An upgraded platform announces the new version LegalNotice ahead: each
// confirmed, unbanned student is emailed once, in batches, and sees the
// banner until "Got it".
func TestPolicyAnnouncementDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s.Log, s.LegalVersion, s.HomeURL = slog.New(slog.NewTextHandler(io.Discard, nil)), "v2", "https://fodycloud.example"
	s.Now = func() time.Time { return now }
	s.RequireVerification = true
	m := &sentMail{}
	s.Mail = m
	const students = policyMailBatch + 5
	for i := range students {
		mustExec(t, s, `INSERT INTO users(email, password_hash, terms_version, email_verified_at) VALUES ($1, '', 'v1', now())`,
			fmt.Sprintf("s%02d@test.internal", i))
	}
	mustExec(t, s, `INSERT INTO users(email, password_hash, terms_version) VALUES ('unconfirmed@test.internal', '', 'v1')`)
	mustExec(t, s, `INSERT INTO users(email, password_hash, terms_version, email_verified_at, banned_at) VALUES ('banned@test.internal', '', 'v1', now(), now())`)
	mustExec(t, s, `INSERT INTO users(email, password_hash, terms_version, email_verified_at) VALUES ('new@test.internal', '', 'v2', now())`)

	if n, err := s.AnnouncePolicies(ctx); err != nil || n != policyMailBatch {
		t.Fatalf("first run emailed %d, %v; want %d", n, err, policyMailBatch)
	}
	p, err := s.PolicyUpdate(ctx)
	if err != nil || p == nil || !p.Pending || !p.Announced || !p.EffectiveAt.Equal(now.Add(LegalNotice)) || p.EffectiveDate != "4 January 2027" {
		t.Fatalf("the announcement: %+v, %v", p, err)
	}
	if n, err := s.AnnouncePolicies(ctx); err != nil || n != 5 {
		t.Fatalf("second run emailed %d, %v; want 5", n, err)
	}
	if n, err := s.AnnouncePolicies(ctx); err != nil || n != 0 {
		t.Fatalf("third run emailed %d, %v; want none", n, err)
	}
	mails := m.sent("policy-update")
	if len(mails) != students {
		t.Fatalf("%d emails, want %d (one per confirmed, unbanned student)", len(mails), students)
	}
	seen := map[string]bool{}
	for _, x := range mails {
		if seen[x.To] || x.To == "unconfirmed@test.internal" || x.To == "banned@test.internal" || x.To == "new@test.internal" {
			t.Errorf("emailed %s (again, or not to be)", x.To)
		}
		seen[x.To] = true
	}
	if d := mails[0].Data.(map[string]any); d["Date"] != "4 January 2027" || d["Pending"] != true || d["Changes"] != "https://fodycloud.example/legal/changes" {
		t.Errorf("email data: %v", d)
	}

	// The banner: shown to v1 students until "Got it", never to v2 ones.
	user := func(email string) *auth.User {
		var id int64
		if err := s.DB.QueryRow(ctx, `SELECT id FROM users WHERE email=$1`, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return &auth.User{ID: id}
	}
	u := user("s00@test.internal")
	if n, err := s.PolicyNotice(ctx, u); err != nil || n == nil || !n.Pending {
		t.Fatalf("no banner for a v1 student: %+v, %v", n, err)
	}
	if n, _ := s.PolicyNotice(ctx, user("new@test.internal")); n != nil {
		t.Errorf("a banner for a student who accepted v2: %+v", n)
	}
	if err := s.AcknowledgePolicies(ctx, &auth.Store{DB: s.DB}, u); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.PolicyNotice(ctx, u); n != nil {
		t.Errorf("the banner stays after Got it: %+v", n)
	}
	// After the date, the others still see it, as already in effect.
	now = now.Add(LegalNotice + time.Hour)
	if n, _ := s.PolicyNotice(ctx, user("s01@test.internal")); n == nil || n.Pending {
		t.Errorf("after the date: %+v", n)
	}
	// A student who confirms their address later is emailed then.
	mustExec(t, s, `UPDATE users SET email_verified_at=now() WHERE email='unconfirmed@test.internal'`)
	if n, err := s.AnnouncePolicies(ctx); err != nil || n != 1 {
		t.Errorf("late confirmation: emailed %d, %v", n, err)
	}
}
