// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/fodydev/fodycloud/internal/plans"
)

// budgetDB is a Service whose default plan shares 512 MB between 3 apps of
// at most 512 MB, and one student with the given apps (all stopped).
func budgetDB(t *testing.T, apps ...string) (*Service, map[string]int64) {
	t.Helper()
	s := testDB(t)
	c, err := plans.Parse([]byte(`{"plans":{"free":{"cpus":0.5,"memory":"512m","memory_total":"512m","disk":"1G","pids":64,"max_apps":3}}}`))
	if err != nil {
		t.Fatal(err)
	}
	s.Plans = c
	ctx := context.Background()
	var uid int64
	if err := s.DB.QueryRow(ctx, `INSERT INTO users(email, password_hash) VALUES ('budget@test.internal', '') RETURNING id`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, name := range apps {
		var id int64
		if err := s.DB.QueryRow(ctx, `INSERT INTO apps(user_id, name, repo_url, branch, node, status)
			VALUES ($1, $2, 'https://codeberg.org/x/y', 'main', 'eu-1', 'stopped') RETURNING id`, uid, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	return s, ids
}

func isQuota(err error) bool {
	var q *QuotaError
	return errors.As(err, &q)
}

// A stopped app gets a container again only if the plan's memory has room,
// and its queued deployment holds that room at once.
func TestBudgetEnqueueDB(t *testing.T) {
	s, id := budgetDB(t, "one", "two")
	ctx := context.Background()
	if _, err := s.enqueue(ctx, id["one"], "build", ""); err != nil {
		t.Fatalf("the first app fits: %v", err)
	}
	if _, err := s.enqueue(ctx, id["two"], "restart", "img"); !isQuota(err) {
		t.Fatalf("the second app needs the memory the first holds: %v", err)
	}
	// An analysis starts no container: it needs no room.
	if _, err := s.enqueue(ctx, id["two"], "detect", ""); err != nil {
		t.Errorf("detect: %v", err)
	}
	// Half the size each: both fit.
	mustExec(t, s, `UPDATE apps SET memory='256m'`)
	if _, err := s.enqueue(ctx, id["two"], "build", ""); err != nil {
		t.Errorf("two apps of 256 MB in 512 MB: %v", err)
	}
	// An app that already holds its room (running) is never refused.
	mustExec(t, s, `UPDATE apps SET status='running', memory=''`)
	if _, err := s.enqueue(ctx, id["two"], "build", ""); err != nil {
		t.Errorf("a running app's deploy: %v", err)
	}
}

// Two stopped apps started at the same time: only one gets the memory.
func TestBudgetConcurrentDB(t *testing.T) {
	s, id := budgetDB(t, "a", "b", "c", "d")
	ctx := context.Background()
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, refused := 0, 0
	for _, app := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			_, err := s.enqueue(ctx, id[app], "build", "")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case isQuota(err):
				refused++
			default:
				t.Errorf("%s: %v", app, err)
			}
		})
	}
	wg.Wait()
	if ok != 1 || refused != 3 {
		t.Errorf("%d started, %d refused; want 1 and 3", ok, refused)
	}
}

// The plan's running apps are counted the same way (positive control: the
// memory alone would let them all in).
func TestBudgetMaxAppsDB(t *testing.T) {
	s, id := budgetDB(t, "a", "b", "c", "d")
	ctx := context.Background()
	mustExec(t, s, `UPDATE apps SET memory='128m'`)
	for _, app := range []string{"a", "b", "c"} {
		if _, err := s.enqueue(ctx, id[app], "build", ""); err != nil {
			t.Fatalf("%s: %v", app, err)
		}
	}
	if _, err := s.enqueue(ctx, id["d"], "build", ""); !isQuota(err) {
		t.Errorf("a fourth app on a plan of 3: %v", err)
	}
}

// PlanInfo reports what the apps hold: sleeping apps count, stopped don't.
func TestBudgetUseDB(t *testing.T) {
	s, _ := budgetDB(t, "a", "b", "c")
	mustExec(t, s, `UPDATE apps SET status='sleeping', memory='256m' WHERE name='a'`)
	mustExec(t, s, `UPDATE apps SET status='running', memory='128m' WHERE name='b'`)
	var uid int64
	if err := s.DB.QueryRow(context.Background(), `SELECT id FROM users`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	info, err := s.planInfo(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	if info.MemoryUsed != 384<<20 || info.MemoryTotal != 512<<20 {
		t.Errorf("used %d of %d", info.MemoryUsed, info.MemoryTotal)
	}
}
