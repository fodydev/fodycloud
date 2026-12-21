// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/ratelimit"
)

// grantsDB is a Service with free (the default), student and research
// plans, and email delivery on (domain grants need it).
func grantsDB(t *testing.T) *Service {
	t.Helper()
	s := testDB(t)
	c, err := plans.Parse([]byte(`{"plans":{
		"free":{"cpus":0.5,"memory":"512m","disk":"1G","pids":64,"max_apps":2},
		"student":{"cpus":1,"memory":"1g","disk":"1G","pids":64,"max_apps":5},
		"research":{"cpus":2,"memory":"4g","disk":"1G","pids":64,"max_apps":10}}}`))
	if err != nil {
		t.Fatal(err)
	}
	s.Plans, s.RequireVerification, s.Log = c, true, slog.New(slog.DiscardHandler)
	return s
}

// student inserts a verified account and returns it with both scopes.
func student(t *testing.T, s *Service, email string) *auth.User {
	t.Helper()
	u := &auth.User{Email: email, EmailVerified: true, Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}
	if err := s.DB.QueryRow(context.Background(), `INSERT INTO users(email, password_hash, email_verified_at)
		VALUES ($1, '', now()) RETURNING id`, email).Scan(&u.ID); err != nil {
		t.Fatal(err)
	}
	return u
}

func planOf(t *testing.T, s *Service, u *auth.User) *PlanInfo {
	t.Helper()
	info, err := s.planInfo(context.Background(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func isInvalid(err error) bool {
	var e *InvalidError
	return errors.As(err, &e)
}

var gradDay = time.Now().Add(180 * 24 * time.Hour).Truncate(time.Second)

func mustGrant(t *testing.T, s *Service, in NewGrant) *Grant {
	t.Helper()
	if in.ValidUntil.IsZero() {
		in.ValidUntil = gradDay
	}
	g, err := s.CreateGrant(context.Background(), &auth.Admin{}, in)
	if err != nil {
		t.Fatalf("create grant %+v: %v", in, err)
	}
	return g
}

func TestCreateGrantDB(t *testing.T) {
	s := grantsDB(t)
	ctx := context.Background()
	ad := &auth.Admin{}
	for _, in := range []NewGrant{
		{Kind: "domain", Domain: "gmail.com", Plan: "student", ValidUntil: gradDay},      // anyone has one
		{Kind: "domain", Domain: "not a domain", Plan: "student", ValidUntil: gradDay},   // not a name
		{Kind: "domain", Domain: "uni.example", Plan: "free", ValidUntil: gradDay},       // the default plan
		{Kind: "domain", Domain: "uni.example", Plan: "nope", ValidUntil: gradDay},       // no such plan
		{Kind: "domain", Domain: "uni.example", Plan: "student", ValidUntil: time.Now()}, // already over
		{Kind: "code", Plan: "student", ValidUntil: gradDay, MaxUses: -1},
		{Kind: "other", Plan: "student", ValidUntil: gradDay},
	} {
		if _, err := s.CreateGrant(ctx, ad, in); !isInvalid(err) {
			t.Errorf("%+v: want refused, got %v", in, err)
		}
	}
	if _, err := s.CreateGrant(ctx, nil, NewGrant{Kind: "code", Plan: "student", ValidUntil: gradDay}); err == nil {
		t.Error("a grant without an admin")
	}

	g := mustGrant(t, s, NewGrant{Kind: "domain", Domain: " @Uni.Example ", Plan: "student"})
	if g.Domain != "uni.example" || g.Code != "" {
		t.Errorf("domain grant: %+v", g)
	}
	if _, err := s.CreateGrant(ctx, ad, NewGrant{Kind: "domain", Domain: "uni.example", Plan: "research", ValidUntil: gradDay}); !isInvalid(err) {
		t.Errorf("a second active grant for the same domain: %v", err)
	}
	if err := s.DisableGrant(ctx, ad, g.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DisableGrant(ctx, ad, g.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("disable twice: %v", err)
	}
	mustGrant(t, s, NewGrant{Kind: "domain", Domain: "uni.example", Plan: "research"}) // replaces the disabled one

	c := mustGrant(t, s, NewGrant{Kind: "code", Plan: "student", MaxUses: 3})
	if c.Code == "" || c.CodeHint != c.Code[:4] {
		t.Errorf("code grant: %+v", c)
	}
	var stored string
	if err := s.DB.QueryRow(ctx, `SELECT value FROM plan_grants WHERE id=$1`, c.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, normalizeGrantCode(c.Code)) || stored != hashGrantCode(normalizeGrantCode(c.Code)) {
		t.Errorf("the code must be stored as its hash only, got %q", stored)
	}
	list, err := s.ListGrants(ctx, ad)
	if err != nil || len(list) != 3 || list[2].DisabledAt == nil || list[0].Code != "" {
		t.Errorf("list (active first, no codes): %+v %v", list, err)
	}

	// Without email delivery, an address proves nothing: no domain grants.
	s.RequireVerification = false
	if _, err := s.CreateGrant(ctx, ad, NewGrant{Kind: "domain", Domain: "other.example", Plan: "student", ValidUntil: gradDay}); !isInvalid(err) {
		t.Errorf("domain grant without email delivery: %v", err)
	}
}

func TestGrantByEmailDB(t *testing.T) {
	s := grantsDB(t)
	ctx := context.Background()
	mustGrant(t, s, NewGrant{Kind: "domain", Domain: "uni.example", Plan: "student"})
	mustGrant(t, s, NewGrant{Kind: "domain", Domain: "lab.uni.example", Plan: "research"})

	ada := student(t, s, "ada@cs.uni.example")
	s.GrantByEmail(ctx, ada.ID)
	if p := planOf(t, s, ada); p.Plan != "student" || p.ValidUntil == nil || !p.ValidUntil.Equal(gradDay) {
		t.Errorf("a subdomain gets its school's plan until the grant's date: %+v", p)
	}
	var note string
	var by *int64
	if err := s.DB.QueryRow(ctx, `SELECT note, changed_by FROM plan_changes WHERE user_id=$1`, ada.ID).Scan(&note, &by); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "school domain uni.example") || by != nil {
		t.Errorf("audit row: %q by %v", note, by)
	}

	bob := student(t, s, "bob@x.lab.uni.example")
	s.GrantByEmail(ctx, bob.ID)
	if p := planOf(t, s, bob); p.Plan != "research" {
		t.Errorf("the most specific domain wins: %s", p.Plan)
	}

	// Never over an admin's plan, and never twice.
	eve := student(t, s, "eve@uni.example")
	if _, err := s.SetPlan(ctx, &auth.Admin{}, eve.Email, "research", nil, "staff"); err != nil {
		t.Fatal(err)
	}
	s.GrantByEmail(ctx, eve.ID)
	s.GrantByEmail(ctx, ada.ID)
	if p := planOf(t, s, eve); p.Plan != "research" || p.ValidUntil != nil {
		t.Errorf("an admin's plan was replaced: %+v", p)
	}
	var uses int
	if err := s.DB.QueryRow(ctx, `SELECT uses FROM plan_grants WHERE value='uni.example'`).Scan(&uses); err != nil || uses != 1 {
		t.Errorf("uses = %d (%v), want 1", uses, err)
	}

	// Look-alikes, unverified addresses and sign-ups without email delivery get nothing.
	mal := student(t, s, "mal@uni.example.evil.test")
	s.GrantByEmail(ctx, mal.ID)
	unv := student(t, s, "unverified@uni.example")
	mustExec(t, s, `UPDATE users SET email_verified_at=NULL WHERE id=$1`, unv.ID)
	s.GrantByEmail(ctx, unv.ID)
	s.RequireVerification = false
	nov := student(t, s, "nov@uni.example")
	s.GrantByEmail(ctx, nov.ID)
	for _, u := range []*auth.User{mal, unv, nov} {
		if p := planOf(t, s, u); p.Plan != plans.Default {
			t.Errorf("%s got %s", u.Email, p.Plan)
		}
	}
}

func TestRedeemCodeDB(t *testing.T) {
	s := grantsDB(t)
	ctx := context.Background()
	one := mustGrant(t, s, NewGrant{Kind: "code", Plan: "student", MaxUses: 1})
	ended := mustGrant(t, s, NewGrant{Kind: "code", Plan: "student"})
	mustExec(t, s, `UPDATE plan_grants SET valid_until=now() - interval '1 day' WHERE id=$1`, ended.ID)
	off := mustGrant(t, s, NewGrant{Kind: "code", Plan: "student"})
	if err := s.DisableGrant(ctx, &auth.Admin{}, off.ID); err != nil {
		t.Fatal(err)
	}

	a := student(t, s, "a@test.internal")
	for _, code := range []string{"", "nope", "ABCD-EFGH-JKLM-NPQR", ended.Code, off.Code} {
		if _, err := s.RedeemCode(ctx, a, code); !isInvalid(err) {
			t.Errorf("code %q: want refused, got %v", code, err)
		}
	}
	ro := *a
	ro.Scopes = []string{auth.ScopeRead}
	if _, err := s.RedeemCode(ctx, &ro, one.Code); !errors.Is(err, ErrForbidden) {
		t.Errorf("read-only token: %v", err)
	}
	unv := student(t, s, "unverified@test.internal")
	unv.EmailVerified = false
	if _, err := s.RedeemCode(ctx, unv, one.Code); !errors.Is(err, ErrForbidden) {
		t.Errorf("unverified email: %v", err)
	}

	// Typed in lower case without dashes; then the code is used up.
	info, err := s.RedeemCode(ctx, a, strings.ToLower(strings.ReplaceAll(one.Code, "-", "")))
	if err != nil || info.Plan != "student" {
		t.Fatalf("redeem: %+v %v", info, err)
	}
	if _, err := s.RedeemCode(ctx, a, one.Code); !isInvalid(err) || !strings.Contains(err.Error(), "already has the student plan") {
		t.Errorf("redeem on a student account: %v", err)
	}
	b := student(t, s, "b@test.internal")
	if _, err := s.RedeemCode(ctx, b, one.Code); !isInvalid(err) {
		t.Errorf("a used-up code: %v", err)
	}

	// Ten students redeem a 3-use code at once: three get the plan.
	three := mustGrant(t, s, NewGrant{Kind: "code", Plan: "research", MaxUses: 3})
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := range 10 {
		u := student(t, s, "c"+string(rune('0'+i))+"@test.internal")
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.RedeemCode(ctx, u, three.Code); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			} else if !isInvalid(err) {
				t.Errorf("redeem: %v", err)
			}
		}()
	}
	wg.Wait()
	if won != 3 {
		t.Errorf("%d students got a 3-use code", won)
	}

	// Guessing is bounded per account.
	s.GrantLimiter = ratelimit.New(2, time.Hour)
	g := student(t, s, "guess@test.internal")
	s.RedeemCode(ctx, g, "AAAA-AAAA-AAAA-AAAA") //nolint:errcheck
	s.RedeemCode(ctx, g, "AAAA-AAAA-AAAA-AAAB") //nolint:errcheck
	if _, err := s.RedeemCode(ctx, g, "AAAA-AAAA-AAAA-AAAC"); !isQuota(err) {
		t.Errorf("third guess in an hour: %v", err)
	}
}
