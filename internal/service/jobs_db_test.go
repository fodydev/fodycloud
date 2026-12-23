// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

// These tests run against a real PostgreSQL: the job queue's guarantees
// live in SQL (row locks, advisory locks, snapshots), which no fake can
// reproduce. They are skipped unless FC_TEST_DATABASE_URL points at a
// server where the user may create databases; scripts/check.sh starts one.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fodydev/fodycloud/internal/db"
	"github.com/fodydev/fodycloud/internal/logtest"
	"github.com/fodydev/fodycloud/internal/plans"
	"github.com/fodydev/fodycloud/internal/secretbox"
)

// testDB creates a throwaway database with the schema applied, dropped at
// the end of the test, and a Service on it whose primary node is eu-1.
func testDB(t *testing.T) *Service {
	t.Helper()
	admin := os.Getenv("FC_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("FC_TEST_DATABASE_URL not set (scripts/check.sh starts a PostgreSQL for these tests)")
	}
	ctx := context.Background()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "fc_test_" + hex.EncodeToString(b)
	root, err := pgxpool.New(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(root.Close)
	if _, err := root.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create the test database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := root.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the test database: %v", err)
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	q := u.Query()
	q.Set("pool_max_conns", "30") // enough for every concurrent claimer at once
	u.RawQuery = q.Encode()
	pool, err := db.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	secrets, err := secretbox.New(bytes.Repeat([]byte{7}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	// Every platform has plans (an app's size comes from its plan).
	catalog, err := plans.Parse([]byte(`{"plans":{"free":{"cpus":1,"memory":"1g","disk":"1G","pids":64,"max_apps":5}}}`))
	if err != nil {
		t.Fatal(err)
	}
	// The strict logger fails the test on a line without a component or
	// with a secret (logtest), like app.go builds it.
	s := &Service{DB: pool, Secrets: secrets, Plans: catalog, Log: logtest.New(t).With("component", "service")}
	if err := s.RegisterPrimary(ctx, PrimaryNode{Region: "eu", Node: "eu-1"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func mustExec(t *testing.T, s *Service, sql string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// newApp inserts an app (on the primary node when node is "") and returns its ID.
func newApp(t *testing.T, s *Service, name, node string) int64 {
	t.Helper()
	ctx := context.Background()
	var uid, id int64
	if err := s.DB.QueryRow(ctx, `INSERT INTO users(email, password_hash) VALUES ($1 || '@test.internal', '')
		ON CONFLICT (email) DO UPDATE SET email=EXCLUDED.email RETURNING id`, name).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(ctx, `INSERT INTO apps(user_id, name, repo_url, branch, node)
		VALUES ($1, $2, 'https://codeberg.org/x/y', 'main', COALESCE(NULLIF($3, ''), 'eu-1')) RETURNING id`, uid, name, node).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// queue adds queued deployments to an app and returns their IDs, oldest first.
func queue(t *testing.T, s *Service, app int64, node string, n int) []int64 {
	t.Helper()
	var ids []int64
	for range n {
		var id int64
		if err := s.DB.QueryRow(context.Background(), `INSERT INTO deployments(app_id, kind, node)
			VALUES ($1, 'build', COALESCE(NULLIF($2, ''), 'eu-1')) RETURNING id`, app, node).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func claim(t *testing.T, s *Service, node string) int64 {
	t.Helper()
	j, err := s.ClaimJob(context.Background(), node)
	if err != nil {
		t.Fatalf("ClaimJob(%s): %v", node, err)
	}
	if j == nil {
		return 0
	}
	return j.DeploymentID
}

// Each deploy removes the app's other containers, so two jobs of one app at
// once can remove each other's new container and leave the app with none.
func TestClaimJobOneJobPerApp(t *testing.T) {
	s := testDB(t)
	a, b := newApp(t, s, "app-a", ""), newApp(t, s, "app-b", "")
	ja := queue(t, s, a, "", 2)
	jb := queue(t, s, b, "", 1)

	if got := claim(t, s, "eu-1"); got != ja[0] {
		t.Fatalf("first claim = %d, want app A's oldest job %d", got, ja[0])
	}
	// Positive control: another app isn't held back by A's build.
	if got := claim(t, s, "eu-1"); got != jb[0] {
		t.Fatalf("second claim = %d, want app B's job %d", got, jb[0])
	}
	if got := claim(t, s, "eu-1"); got != 0 {
		t.Fatalf("claimed job %d while app A's job %d is building", got, ja[0])
	}
	// Nor while it deploys: that's when it swaps the app's containers.
	if err := s.SetJobStatus(context.Background(), ja[0], "deploying"); err != nil {
		t.Fatal(err)
	}
	if got := claim(t, s, "eu-1"); got != 0 {
		t.Fatalf("claimed job %d while app A's job %d is deploying", got, ja[0])
	}
	// Once A's job ends, its next one runs.
	if err := s.FinishJob(context.Background(), &Job{DeploymentID: ja[0], AppID: a}, nil); err != nil {
		t.Fatal(err)
	}
	if got := claim(t, s, "eu-1"); got != ja[1] {
		t.Fatalf("claim after A's first job ended = %d, want %d", got, ja[1])
	}
}

// Workers claim at the same moment (several on the primary, one per agent
// poll): even then, at most one job of an app may be taken.
func TestClaimJobConcurrentClaims(t *testing.T) {
	s := testDB(t)
	const workers = 20
	race := func(node string) []int64 {
		var (
			mu    sync.Mutex
			got   []int64
			wg    sync.WaitGroup
			start = make(chan struct{})
		)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				j, err := s.ClaimJob(context.Background(), node)
				if err != nil {
					t.Error(err)
					return
				}
				if j != nil {
					mu.Lock()
					got = append(got, j.AppID)
					mu.Unlock()
				}
			}()
		}
		close(start)
		wg.Wait()
		return got
	}
	// Several rounds: the race between two claims is a matter of timing.
	for round := range 20 {
		mustExec(t, s, `DELETE FROM deployments`)
		mustExec(t, s, `DELETE FROM apps`)
		c := newApp(t, s, "app-c", "")
		queue(t, s, c, "", 5)
		if got := race("eu-1"); len(got) != 1 {
			t.Fatalf("round %d: %d jobs of one app claimed at once, want 1", round, len(got))
		}
	}
	// Positive control: with five apps, five jobs run at once.
	mustExec(t, s, `DELETE FROM deployments`)
	mustExec(t, s, `DELETE FROM apps`)
	for _, n := range []string{"app-1", "app-2", "app-3", "app-4", "app-5"} {
		queue(t, s, newApp(t, s, n, ""), "", 2)
	}
	got := race("eu-1")
	seen := map[int64]bool{}
	for _, app := range got {
		if seen[app] {
			t.Fatalf("two jobs of app %d claimed at once", app)
		}
		seen[app] = true
	}
	if len(got) != 5 {
		t.Fatalf("%d jobs claimed for five apps, want 5", len(got))
	}
}

// A node's worker only takes its own jobs; jobs with no node belong to the
// primary node.
func TestClaimJobPerNode(t *testing.T) {
	s := testDB(t)
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('cm-1', 'cm', '203.0.113.12')`)
	onCM := queue(t, s, newApp(t, s, "app-cm", "cm-1"), "cm-1", 1)
	onPrimary := queue(t, s, newApp(t, s, "app-eu", ""), "", 1)

	if got := claim(t, s, "eu-1"); got != onPrimary[0] {
		t.Fatalf("eu-1 claimed %d, want its own job %d", got, onPrimary[0])
	}
	if got := claim(t, s, "eu-1"); got != 0 {
		t.Fatalf("eu-1 claimed cm-1's job %d", got)
	}
	if got := claim(t, s, "cm-1"); got != onCM[0] {
		t.Fatalf("cm-1 claimed %d, want its job %d", got, onCM[0])
	}
}
