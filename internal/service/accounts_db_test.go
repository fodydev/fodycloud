// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/node"
)

// removals records what was removed from each server; other operations
// aren't expected (the embedded nil Runtime panics on them).
type removals struct {
	mu   sync.Mutex
	done map[string][]string // node → "remove app", "volume app"…
}

func (r *removals) For(n string) (node.Runtime, error) { return &removalsOn{rec: r, name: n}, nil }

func (r *removals) on(n string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.done[n])
}

type removalsOn struct {
	node.Runtime // nil: any other operation panics
	rec          *removals
	name         string
}

func (r *removalsOn) note(what string) error {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	if r.rec.done == nil {
		r.rec.done = map[string][]string{}
	}
	r.rec.done[r.name] = append(r.rec.done[r.name], what)
	return nil
}

func (r *removalsOn) Remove(_ context.Context, app string) error { return r.note("remove " + app) }
func (r *removalsOn) RemoveValkey(_ context.Context, app string) error {
	return r.note("cache " + app)
}
func (r *removalsOn) RemoveVolume(_ context.Context, app string) error {
	return r.note("volume " + app)
}
func (r *removalsOn) VolumeMissing(context.Context, string) bool { return false }
func (r *removalsOn) DropDB(context.Context, int64) error        { return r.note("database") }

// Deleting an account removes its apps the way deleting each app does:
// refused while one moves, and the copies earlier moves left on other
// servers are removed too (the rows that track them go with the account).
func TestDeleteAccountEmptiesEveryServerDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	rec := &removals{}
	s.Runtimes = rec
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon'), ('et', 'Ethiopia')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('cm-1', 'cm', '203.0.113.12'), ('et-1', 'et', '203.0.113.11')`)
	id := newApp(t, s, "shop", "et-1")
	var uid int64
	var email string
	if err := s.DB.QueryRow(ctx, `SELECT u.id, u.email FROM apps a JOIN users u ON u.id=a.user_id WHERE a.id=$1`, id).Scan(&uid, &email); err != nil {
		t.Fatal(err)
	}
	u := &auth.User{ID: uid, Email: email, Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}
	store := &auth.Store{DB: s.DB, Log: logtest.New(t).With("component", "auth")}
	// An earlier move from cm-1 whose copy there wasn't removed yet, and a
	// move in progress.
	mustExec(t, s, `INSERT INTO deployments(app_id, kind, status, node, from_node) VALUES ($1, 'move', 'running', 'et-1', 'cm-1')`, id)
	mustExec(t, s, `INSERT INTO deployments(app_id, kind, status, node, from_node) VALUES ($1, 'move', 'building', 'cm-1', 'et-1')`, id)

	err := s.DeleteAccount(ctx, store, u, email)
	if ie, ok := err.(*InvalidError); !ok || !strings.Contains(ie.Msg, "shop is moving") {
		t.Fatalf("deleting an account during a move: %v", err)
	}
	if len(rec.on("et-1"))+len(rec.on("cm-1")) != 0 {
		t.Fatalf("removed things while refusing: %v", rec.done)
	}

	mustExec(t, s, `UPDATE deployments SET status='failed' WHERE status='building'`)
	mustExec(t, s, `UPDATE deployments SET cleaned_at=now() WHERE status='failed'`) // that copy was emptied
	if err := s.DeleteAccount(ctx, store, u, email); err != nil {
		t.Fatal(err)
	}
	if got := rec.on("et-1"); !slices.Contains(got, "remove shop") || !slices.Contains(got, "volume shop") {
		t.Errorf("the app's server: %v", got)
	}
	if got := rec.on("cm-1"); !slices.Contains(got, "remove shop") || !slices.Contains(got, "volume shop") {
		t.Errorf("the copy an earlier move left on cm-1 wasn't removed: %v", got)
	}
	var left int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM users WHERE id=$1`, uid).Scan(&left); err != nil || left != 0 {
		t.Errorf("the account is still there: %d, %v", left, err)
	}
}
