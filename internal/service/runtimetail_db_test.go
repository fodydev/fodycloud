// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/deployer"
)

// A replaced version's output is saved on its own app's deployment only,
// for the app's last KeptRuntimeTails versions, and read back by its owner.
func TestRuntimeTailsDB(t *testing.T) {
	s := testDB(t)
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	ctx := context.Background()
	user := func(email string) *auth.User {
		var id int64
		if err := s.DB.QueryRow(ctx, `INSERT INTO users(email, password_hash) VALUES ($1, '') RETURNING id`, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return &auth.User{ID: id, Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}
	}
	app := func(u *auth.User, name string) int64 {
		var id int64
		if err := s.DB.QueryRow(ctx, `INSERT INTO apps(user_id, name, repo_url, branch, node, status)
			VALUES ($1, $2, 'https://codeberg.org/x/y', 'main', 'eu-1', 'running') RETURNING id`, u.ID, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	depl := func(app int64) int64 {
		var id int64
		if err := s.DB.QueryRow(ctx, `INSERT INTO deployments(app_id, kind, status, node) VALUES ($1, 'build', 'superseded', 'eu-1') RETURNING id`, app).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	alice, bob := user("alice@test.internal"), user("bob@test.internal")
	blog, shop := app(alice, "blog"), app(bob, "shop")
	theirs := depl(shop)

	if id, log, err := s.PreviousRuntimeLog(ctx, alice, "blog"); err != nil || id != 0 || log != "" {
		t.Fatalf("PreviousRuntimeLog before any replacement = %d, %q, %v; want nothing", id, log, err)
	}
	var ids []int64
	for i := range 5 {
		id := depl(blog)
		ids = append(ids, id)
		// A stray label naming another app's deployment is ignored.
		if err := s.SaveRuntimeTails(ctx, blog, []deployer.Replaced{
			{DeploymentID: id, Log: fmt.Sprintf("\x1b[31mversion %d\x1b[0m\n", i)},
			{DeploymentID: theirs, Log: "not yours\n"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.RuntimeTail(ctx, bob, "shop", theirs); err != nil || got != "" {
		t.Errorf("another app's deployment got %q, %v; want nothing", got, err)
	}
	for i, id := range ids {
		want := ""
		if i >= len(ids)-KeptRuntimeTails {
			want = fmt.Sprintf("version %d\n", i)
		}
		if got, err := s.RuntimeTail(ctx, alice, "blog", id); err != nil || got != want {
			t.Errorf("deployment %d's tail = %q, %v; want %q (escapes removed, the last %d kept)", i, got, err, want, KeptRuntimeTails)
		}
	}
	if id, log, err := s.PreviousRuntimeLog(ctx, alice, "blog"); err != nil || id != ids[4] || log != "version 4\n" {
		t.Errorf("PreviousRuntimeLog = %d, %q, %v; want the newest", id, log, err)
	}
	if _, _, err := s.PreviousRuntimeLog(ctx, bob, "blog"); !errors.Is(err, ErrNotFound) {
		t.Errorf("another user's PreviousRuntimeLog = %v, want ErrNotFound", err)
	}
	if _, err := s.RuntimeTail(ctx, bob, "blog", ids[4]); !errors.Is(err, ErrNotFound) {
		t.Errorf("another user's RuntimeTail = %v, want ErrNotFound", err)
	}
}
