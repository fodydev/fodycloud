// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/deployer"
)

// Students move their apps to another open region, admins to any active
// server; a move switches the app (and its queued jobs) only once it runs
// on the new server; rollbacks only use images of the app's server.
func TestMoveDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon'), ('et', 'Ethiopia')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('cm-1', 'cm', '203.0.113.12'), ('cm-2', 'cm', '203.0.113.13'), ('et-1', 'et', '203.0.113.11')`)
	id := newApp(t, s, "shop", "et-1")
	var uid int64
	if err := s.DB.QueryRow(ctx, `SELECT user_id FROM apps WHERE id=$1`, id).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u := &auth.User{ID: uid, Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}
	other := &auth.User{ID: uid + 1000, Scopes: u.Scopes}
	readOnly := &auth.User{ID: uid, Scopes: []string{auth.ScopeRead}}
	isInvalid := func(err error, msg string) bool {
		var ie *InvalidError
		return errors.As(err, &ie) && strings.Contains(ie.Msg, msg)
	}

	if _, err := s.MoveApp(ctx, u, "shop", "cm", "shop"); !isInvalid(err, "deploy the app before moving it") {
		t.Fatalf("an undeployed app moved: %v", err)
	}
	// Deployed: a running build of commit abc on et-1.
	var built int64
	if err := s.DB.QueryRow(ctx, `INSERT INTO deployments(app_id, kind, status, image, commit_sha, node, finished_at)
		VALUES ($1, 'build', 'running', 'fodycloud/app-shop:1', 'abc', 'et-1', now()) RETURNING id`, id).Scan(&built); err != nil {
		t.Fatal(err)
	}
	// Then restarted (adding storage does): the restart runs the same image.
	var restarted int64
	if err := s.DB.QueryRow(ctx, `INSERT INTO deployments(app_id, kind, status, image, node, finished_at)
		VALUES ($1, 'restart', 'running', 'fodycloud/app-shop:1', 'et-1', now()) RETURNING id`, id).Scan(&restarted); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE deployments SET status='superseded' WHERE id=$1`, built)
	mustExec(t, s, `UPDATE apps SET status='running', stack_confirmed=true, current_deployment_id=$2 WHERE id=$1`, id, restarted)

	for _, c := range []struct {
		u                *auth.User
		region, confirm  string
		want             string
		forbid, notFound bool
	}{
		{u: readOnly, region: "cm", confirm: "shop", forbid: true},
		{u: other, region: "cm", confirm: "shop", notFound: true},
		{u: u, region: "cm", confirm: "nope", want: "confirmation does not match"},
		{u: u, region: "et", confirm: "shop", want: "already in this region"},
		{u: u, region: "mars", confirm: "shop", want: "unknown region"},
	} {
		_, err := s.MoveApp(ctx, c.u, "shop", c.region, c.confirm)
		switch {
		case c.forbid && !errors.Is(err, ErrForbidden), c.notFound && !errors.Is(err, ErrNotFound),
			c.want != "" && !isInvalid(err, c.want):
			t.Errorf("MoveApp(%s, %q): %v", c.region, c.confirm, err)
		}
	}
	mustExec(t, s, `UPDATE regions SET status='closed' WHERE name='cm'`)
	if _, err := s.MoveApp(ctx, u, "shop", "cm", "shop"); !isInvalid(err, "doesn't accept new apps") {
		t.Errorf("moved to a closed region: %v", err)
	}
	mustExec(t, s, `UPDATE regions SET status='open' WHERE name='cm'`)
	// A queued deployment: wait for it.
	q := queue(t, s, id, "et-1", 1)[0]
	if _, err := s.MoveApp(ctx, u, "shop", "cm", "shop"); !isInvalid(err, "wait for the app's current deployment") {
		t.Errorf("moved with a deployment queued: %v", err)
	}
	mustExec(t, s, `UPDATE deployments SET status='cancelled' WHERE id=$1`, q)

	d, err := s.MoveApp(ctx, u, "shop", "cm", "shop")
	if err != nil {
		t.Fatal(err)
	}
	var node, from string
	if err := s.DB.QueryRow(ctx, `SELECT node, from_node FROM deployments WHERE id=$1`, d.ID).Scan(&node, &from); err != nil {
		t.Fatal(err)
	}
	if d.Kind != "move" || d.Region != "cm" || from != "et-1" || (node != "cm-1" && node != "cm-2") {
		t.Fatalf("move %+v to %s from %s", d, node, from)
	}
	if a, err := s.GetApp(ctx, u, "shop"); err != nil || !a.Moving {
		t.Errorf("during a move, Moving = %v (%v)", a != nil && a.Moving, err)
	}
	if next, err := s.NextMoveAt(ctx, u, "shop"); err != nil || next == nil || next.Sub(d.CreatedAt) != MoveEvery {
		t.Errorf("NextMoveAt during a move = %v, %v", next, err)
	}
	if _, err := s.NextMoveAt(ctx, other, "shop"); !errors.Is(err, ErrNotFound) {
		t.Errorf("NextMoveAt of another user's app: %v", err)
	}
	if _, err := s.AddService(ctx, u, "shop", "volume"); !errors.Is(err, errMoving) {
		t.Errorf("storage added during a move: %v", err)
	}
	if err := s.DeleteApp(ctx, u, "shop", "shop"); !errors.Is(err, errMoving) {
		t.Errorf("app deleted during a move: %v", err)
	}
	if st, err := s.WakeApp(ctx, "shop"); st != "moving" || err != nil {
		t.Errorf("WakeApp during a move = %q, %v", st, err)
	}

	// The new server's worker claims it, with the commit to rebuild.
	j, err := s.ClaimJob(ctx, node)
	if err != nil || j == nil || j.DeploymentID != d.ID || j.FromNode != "et-1" || j.Commit != "abc" {
		t.Fatalf("claim on %s: %+v, %v", node, j, err)
	}
	// Built: the app's name points to the new server, which gets its
	// certificate when the app starts there.
	if z, _ := s.AppsZone(ctx); z["shop"] != "203.0.113.11" {
		t.Errorf("during the build, shop points to %q, want et-1", z["shop"])
	}
	mustExec(t, s, `UPDATE deployments SET status='deploying' WHERE id=$1`, d.ID)
	want := map[string]string{"cm-1": "203.0.113.12", "cm-2": "203.0.113.13"}[node]
	if z, _ := s.AppsZone(ctx); z["shop"] != want {
		t.Errorf("deploying the move, shop points to %q, want %s", z["shop"], want)
	}
	// Restart, rollback, stop and start would act on the server it leaves.
	if _, err := s.Restart(ctx, u, "shop"); !errors.Is(err, errMoving) {
		t.Errorf("restart during a move: %v", err)
	}
	if _, err := s.Rollback(ctx, u, "shop"); !errors.Is(err, errMoving) {
		t.Errorf("rollback during a move: %v", err)
	}
	if err := s.StopApp(ctx, u, "shop"); !errors.Is(err, errMoving) {
		t.Errorf("stop during a move: %v", err)
	}
	if err := s.StartApp(ctx, u, "shop"); !errors.Is(err, errMoving) {
		t.Errorf("start during a move: %v", err)
	}
	// A build queued meanwhile (for the old server) follows the app.
	queue(t, s, id, "et-1", 1)
	if j2, _ := s.ClaimJob(ctx, "et-1"); j2 != nil {
		t.Fatal("a job of the moving app ran on its old server")
	}
	if err := s.SetJobBuilt(ctx, j.DeploymentID, "fodycloud/app-shop:9", "abc"); err != nil {
		t.Fatal(err)
	}
	if running, err := s.CompleteMove(ctx, j, true); err != nil || !running {
		t.Fatalf("CompleteMove = %v, %v", running, err)
	}
	var appNode, status string
	var cur int64
	if err := s.DB.QueryRow(ctx, `SELECT node, status, current_deployment_id FROM apps WHERE id=$1`, id).Scan(&appNode, &status, &cur); err != nil {
		t.Fatal(err)
	}
	if appNode != node || status != "running" || cur != d.ID {
		t.Errorf("after the move: node %s, status %s, current %d", appNode, status, cur)
	}
	var queued string
	if err := s.DB.QueryRow(ctx, `SELECT node FROM deployments WHERE app_id=$1 AND status='queued'`, id).Scan(&queued); err != nil || queued != node {
		t.Errorf("the queued build runs on %q (%v), want %s", queued, err, node)
	}
	mustExec(t, s, `UPDATE deployments SET status='cancelled' WHERE app_id=$1 AND status='queued'`, id)

	// The old server still holds the app until its cleanup is recorded.
	if list, err := s.PendingMoveCleanups(ctx, node); err != nil || len(list) != 1 || list[0].Node != "et-1" {
		t.Fatalf("pending cleanups %+v, %v", list, err)
	}
	if err := s.MoveCleaned(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PendingMoveCleanups(ctx, node); len(list) != 0 {
		t.Errorf("cleanup still pending: %+v", list)
	}

	// The image built on et-1 isn't on the new server: no rollback.
	if _, err := s.Rollback(ctx, u, "shop"); !isInvalid(err, "no previous successful deployment") {
		t.Errorf("rollback to an image of the old server: %v", err)
	}
	// Once an hour.
	if _, err := s.MoveApp(ctx, u, "shop", "et", "shop"); err == nil || !strings.Contains(err.Error(), "once an hour") {
		t.Errorf("a second move within the hour: %v", err)
	}

	// Admins: any active server, even in a closed region, never a draining one.
	mustExec(t, s, `UPDATE deployments SET created_at = now() - interval '2 hours' WHERE id=$1`, d.ID)
	if a, _ := s.GetApp(ctx, u, "shop"); a == nil || a.Moving {
		t.Error("Moving still set after the move")
	}
	if next, err := s.NextMoveAt(ctx, u, "shop"); err != nil || next != nil {
		t.Errorf("NextMoveAt two hours after the move = %v, %v", next, err)
	}
	admin := &auth.Admin{ID: 1}
	if _, err := s.AdminMoveApp(ctx, nil, "shop", "et-1"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a non-admin moved an app: %v", err)
	}
	if _, err := s.AdminMoveApp(ctx, admin, "shop", node); !isInvalid(err, "already runs on") {
		t.Errorf("moved to its own server: %v", err)
	}
	mustExec(t, s, `UPDATE nodes SET status='draining' WHERE name='et-1'`)
	if _, err := s.AdminMoveApp(ctx, admin, "shop", "et-1"); !isInvalid(err, "draining") {
		t.Errorf("moved to a draining server: %v", err)
	}
	mustExec(t, s, `UPDATE regions SET status='closed' WHERE name='eu'`)
	mails := &sentMail{}
	s.Mail = mails
	if d2, err := s.AdminMoveApp(ctx, admin, "shop", "eu-1"); err != nil || d2.Kind != "move" {
		t.Errorf("admin move to the closed region's server: %+v, %v", d2, err)
	}
	// The student is told (the terms promise it).
	if m := mails.sent("app-moved-by-admin"); len(m) != 1 || m[0].To != "shop@test.internal" || m[0].Data.(map[string]any)["App"] != "shop" {
		t.Errorf("the admin's move emailed %+v", mails.list)
	}

	// A move the control plane's restart interrupted is listed for undoing.
	j3, err := s.ClaimJob(ctx, "eu-1")
	if err != nil || j3 == nil {
		t.Fatalf("claim the admin's move: %v", err)
	}
	if list, err := s.InterruptedMoves(ctx, "eu-1"); err != nil || len(list) != 1 || list[0].FromNode != node {
		t.Errorf("interrupted moves %+v, %v", list, err)
	}
	// It failed and eu-1 couldn't be emptied: eu-1 is emptied later…
	if err := s.FinishJob(ctx, j3, errors.New("eu-1 unreachable")); err != nil {
		t.Fatal(err)
	}
	if list, err := s.PendingMoveCleanups(ctx, "eu-1"); err != nil || len(list) != 1 || list[0].Node != "eu-1" {
		t.Errorf("cleanups after a failed move %+v, %v: want eu-1 (the new server)", list, err)
	}
	// …unless the app runs there by then.
	mustExec(t, s, `UPDATE apps SET node='eu-1' WHERE id=$1`, id)
	if list, _ := s.PendingMoveCleanups(ctx, "eu-1"); len(list) != 0 {
		t.Errorf("the server the app runs on is listed for cleanup: %+v", list)
	}
}

// Two moves of one app can't be queued, a move never empties the server
// the app runs on, and a stopped app (or a suspended account's) stays
// stopped once moved.
func TestMoveSafetyDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon'), ('et', 'Ethiopia')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, public_ip) VALUES ('cm-1', 'cm', '203.0.113.12'), ('et-1', 'et', '203.0.113.11')`)
	id := newApp(t, s, "blog", "et-1")
	var uid int64
	if err := s.DB.QueryRow(ctx, `SELECT user_id FROM apps WHERE id=$1`, id).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	var built int64
	if err := s.DB.QueryRow(ctx, `INSERT INTO deployments(app_id, kind, status, image, commit_sha, node, finished_at)
		VALUES ($1, 'build', 'running', 'fodycloud/app-blog:1', 'abc', 'et-1', now()) RETURNING id`, id).Scan(&built); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE apps SET status='running', stack_confirmed=true, current_deployment_id=$2 WHERE id=$1`, id, built)
	u := &auth.User{ID: uid, Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}
	admin := &auth.Admin{ID: 1}
	s.Mail = &sentMail{}

	// A double submit, or a student and an admin at once: one move.
	errs := make(chan error, 8)
	for i := range 8 {
		go func() {
			var err error
			if i%2 == 0 {
				_, err = s.MoveApp(ctx, u, "blog", "cm", "blog")
			} else {
				_, err = s.AdminMoveApp(ctx, admin, "blog", "cm-1")
			}
			errs <- err
		}()
	}
	ok := 0
	for range 8 {
		if err := <-errs; err == nil {
			ok++
		} else if !errors.Is(err, errMoveBusy) && !strings.Contains(err.Error(), "once an hour") {
			t.Errorf("concurrent move: %v", err)
		}
	}
	var moves int
	mustQuery(t, s, `SELECT count(*) FROM deployments WHERE kind='move' AND app_id=`+strconv.FormatInt(id, 10), &moves)
	if ok != 1 || moves != 1 {
		t.Fatalf("concurrent moves: %d accepted, %d rows; want 1", ok, moves)
	}
	// The database refuses a second active move even past the checks.
	if _, err := s.DB.Exec(ctx, `INSERT INTO deployments(app_id, kind, node, from_node) VALUES ($1, 'move', 'cm-1', 'et-1')`, id); err == nil {
		t.Error("a second active move was inserted")
	}

	// Stopped during the build: the move doesn't start it, and keeps it stopped.
	j, err := s.ClaimJob(ctx, "cm-1")
	if err != nil || j == nil || j.Kind != "move" {
		t.Fatalf("claim the move: %+v, %v", j, err)
	}
	if start, err := s.MoveShouldStart(ctx, id); err != nil || !start {
		t.Errorf("a running app's MoveShouldStart = %v, %v", start, err)
	}
	mustExec(t, s, `UPDATE apps SET status='stopped' WHERE id=$1`, id)
	if start, err := s.MoveShouldStart(ctx, id); err != nil || start {
		t.Errorf("a stopped app's MoveShouldStart = %v, %v", start, err)
	}
	mustExec(t, s, `UPDATE deployments SET status='deploying' WHERE id=$1`, j.DeploymentID)
	if running, err := s.CompleteMove(ctx, j, false); err != nil || running {
		t.Errorf("CompleteMove of a stopped app = %v, %v", running, err)
	}
	var appNode, status string
	mustQuery(t, s, `SELECT node, status FROM apps WHERE id=`+strconv.FormatInt(id, 10), &appNode, &status)
	if appNode != "cm-1" || status != "stopped" {
		t.Errorf("after moving a stopped app: node %s, status %s", appNode, status)
	}

	// A cleanup never empties the server the app runs on.
	rec := &removals{}
	for _, n := range []string{"cm-1", "et-1"} {
		rt, _ := rec.For(n)
		if err := s.EmptyMoveCopy(ctx, rt, n, id, "blog"); err != nil {
			t.Fatal(err)
		}
	}
	if got := rec.on("cm-1"); len(got) != 0 {
		t.Errorf("the app's own server was emptied: %v", got)
	}
	if got := rec.on("et-1"); len(got) == 0 {
		t.Error("the old server wasn't emptied")
	}

	// Suspended: students can't move; a running app suspended mid-move is
	// stopped once moved (CompleteMove says so).
	mustExec(t, s, `UPDATE deployments SET created_at = now() - interval '2 hours' WHERE app_id=$1`, id)
	mustExec(t, s, `UPDATE apps SET status='running' WHERE id=$1`, id)
	mustExec(t, s, `UPDATE users SET banned_at=now() WHERE id=$1`, uid)
	if _, err := s.MoveApp(ctx, u, "blog", "et", "blog"); err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Errorf("a suspended account's app moved: %v", err)
	}
	d, err := s.AdminMoveApp(ctx, admin, "blog", "et-1")
	if err != nil {
		t.Fatal(err)
	}
	j2, err := s.ClaimJob(ctx, "et-1")
	if err != nil || j2 == nil || j2.DeploymentID != d.ID {
		t.Fatalf("claim the admin's move: %+v, %v", j2, err)
	}
	if running, err := s.CompleteMove(ctx, j2, true); err != nil || running {
		t.Errorf("CompleteMove of a suspended account's app = %v, %v", running, err)
	}
	mustQuery(t, s, `SELECT status FROM apps WHERE id=`+strconv.FormatInt(id, 10), &status)
	if status != "stopped" {
		t.Errorf("a suspended account's moved app is %s", status)
	}

	// Deleted meanwhile: CompleteMove fails, so the worker empties the new server.
	mustExec(t, s, `DELETE FROM apps WHERE id=$1`, id)
	if _, err := s.CompleteMove(ctx, j2, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("CompleteMove of a deleted app: %v", err)
	}
}

// Every server with an agent must have the zone before a moved app starts;
// without nodes (no hub) nothing is waited for.
func TestStaleZoneCopiesDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	mustExec(t, s, `INSERT INTO regions(name, label) VALUES ('cm', 'Cameroon')`)
	mustExec(t, s, `INSERT INTO nodes(name, region, token_hash) VALUES ('cm-1', 'cm', 'h1'), ('cm-2', 'cm', 'h2'), ('cm-3', 'cm', '')`)
	since := time.Now()
	if stale, err := s.StaleZoneCopies(ctx, since); err != nil || stale != nil {
		t.Errorf("without apps DNS: %v, %v", stale, err)
	}
	s.AppsDNS = true
	copies := map[string]time.Time{"cm-1": since.Add(time.Second)}
	s.ZoneCopies = func() map[string]time.Time { return copies }
	// cm-2 never fetched; cm-3 has no agent (removed from the configuration).
	if stale, err := s.StaleZoneCopies(ctx, since); err != nil || !slices.Equal(stale, []string{"cm-2"}) {
		t.Errorf("stale copies %v, %v; want [cm-2]", stale, err)
	}
	copies["cm-2"] = since
	if stale, err := s.StaleZoneCopies(ctx, since); err != nil || len(stale) != 0 {
		t.Errorf("stale copies %v, %v; want none", stale, err)
	}
}
