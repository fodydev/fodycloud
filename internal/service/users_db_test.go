// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
)

// The admin panel's user list: searched by email, a page at a time, newest
// first; a search's "%" and "_" are plain characters.
func TestFindUsersDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	admin := &auth.Admin{ID: 1}
	for i := range UsersPageSize + 5 {
		mustExec(t, s, `INSERT INTO users(email, password_hash, created_at) VALUES ($1, '', now() - make_interval(mins => $2))`,
			fmt.Sprintf("student%02d@uni.test", i), UsersPageSize+5-i)
	}
	mustExec(t, s, `INSERT INTO users(email, password_hash) VALUES ('ada_100%@lab.test', '')`)

	p, err := s.FindUsers(ctx, admin, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != UsersPageSize+6 || p.Pages != 2 || len(p.Users) != UsersPageSize || p.Users[0].Email != "ada_100%@lab.test" {
		t.Errorf("first page: total %d, %d pages, %d users, first %s", p.Total, p.Pages, len(p.Users), p.Users[0].Email)
	}
	if p, _ := s.FindUsers(ctx, admin, "", 9); p.Page != 2 || len(p.Users) != 6 {
		t.Errorf("a page past the end gives the last: page %d, %d users", p.Page, len(p.Users))
	}
	if p, _ := s.FindUsers(ctx, admin, "STUDENT07", 1); p.Total != 1 || p.Users[0].Email != "student07@uni.test" {
		t.Errorf("search ignores case: %+v", p)
	}
	if p, _ := s.FindUsers(ctx, admin, "0%", 1); p.Total != 1 {
		t.Errorf(`"0%%" matched %d users, want the one containing it`, p.Total)
	}
	if p, _ := s.FindUsers(ctx, admin, "a_1", 1); p.Total != 1 {
		t.Errorf(`"a_1" matched %d users`, p.Total)
	}
	if u, err := s.UserByEmail(ctx, admin, " Student07@uni.test "); err != nil || u.Email != "student07@uni.test" {
		t.Errorf("UserByEmail: %+v, %v", u, err)
	}
	if _, err := s.UserByEmail(ctx, admin, "tudent07@uni.test"); !errors.Is(err, ErrNotFound) {
		t.Errorf("part of an email: got %v, want ErrNotFound", err)
	}
	if _, err := s.UserByEmail(ctx, nil, "student07@uni.test"); err == nil {
		t.Error("UserByEmail without an admin works")
	}
	if _, err := s.FindUsers(ctx, nil, "", 1); err == nil {
		t.Error("FindUsers without an admin")
	}
}
