// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/ratelimit"
	"github.com/fodydev/fodycloud/internal/stacks"
)

// A refused request (invalid name, unknown stack, unconfirmed app) costs no
// build: the per-user build rate is spent only once a build is queued. The
// e2e suite's student ran out of builds on its refused requests.
func TestRefusedRequestsSpendNoBuildDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	s.BuildLimiter = ratelimit.New(1, time.Hour)
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	id := newApp(t, s, "rate", "")
	var uid int64
	if err := s.DB.QueryRow(ctx, `SELECT user_id FROM apps WHERE id=$1`, id).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u := &auth.User{ID: uid, Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}

	var inv *InvalidError
	if _, _, err := s.CreateApp(ctx, u, NewApp{Name: "Not A Name!", RepoURL: "https://codeberg.org/x/y"}); !errors.As(err, &inv) {
		t.Fatalf("invalid name: %v", err)
	}
	if _, err := s.Deploy(ctx, u, "rate"); !errors.As(err, &inv) {
		t.Fatalf("deploy of an unconfirmed app: %v", err)
	}
	if _, err := s.ConfirmStack(ctx, u, "rate", stacks.Stack{Language: "cobol"}); !errors.As(err, &inv) {
		t.Fatalf("unknown stack: %v", err)
	}
	if err := s.canBuild(u); err != nil {
		t.Fatalf("the refused requests spent the only build: %v", err)
	}
	var quota *QuotaError
	if err := s.canBuild(u); !errors.As(err, &quota) { // positive control: the limit applies
		t.Fatalf("second build: %v", err)
	}
}
