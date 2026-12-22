// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
)

// A refused session or token says why (the web and API layers log it), and
// every way credentials end leaves a log line with its reason, never the
// token itself.
func TestSessionRefusalReasonsDB(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	var logs bytes.Buffer
	store := &auth.Store{DB: s.DB, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	u, err := store.CreateUser(ctx, "reasons@fc.test", "correct horse battery", true)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error, want string) {
		t.Helper()
		if !errors.Is(err, auth.ErrUnauthenticated) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want ErrUnauthenticated with %q", what, err, want)
		}
	}

	_, err = store.SessionUser(ctx, "")
	refused("no cookie", err, "no session")
	_, err = store.SessionUser(ctx, "never-issued")
	refused("unknown", err, "unknown session")

	tok, err := store.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.SessionUser(ctx, tok); err != nil || got.ID != u.ID { // positive control
		t.Fatalf("fresh session: %v, %v", got, err)
	}
	mustExec(t, s, `UPDATE sessions SET expires_at = now() - interval '1 minute' WHERE user_id=$1`, u.ID)
	got, err := store.SessionUser(ctx, tok)
	refused("expired", err, "session expired at")
	if got == nil || got.ID != u.ID {
		t.Errorf("an expired session should name its user for the log, got %v", got)
	}
	mustExec(t, s, `UPDATE sessions SET expires_at = now() + interval '1 day' WHERE user_id=$1`, u.ID)
	mustExec(t, s, `UPDATE users SET banned_at = now() WHERE id=$1`, u.ID)
	_, err = store.SessionUser(ctx, tok)
	refused("suspended", err, "user suspended")
	mustExec(t, s, `UPDATE users SET banned_at = NULL WHERE id=$1`, u.ID)

	// Tokens.
	_, err = store.TokenUser(ctx, "fc_never-issued")
	refused("unknown token", err, "unknown token")
	_, err = store.TokenUser(ctx, "fca_admin")
	refused("admin token", err, "not a student token")
	api, err := store.CreateToken(ctx, u.ID, "ci", []string{auth.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TokenUser(ctx, api); err != nil { // positive control
		t.Fatal(err)
	}

	// Ends of credentials are logged with their reason.
	if err := store.RevokeAll(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	_, err = store.TokenUser(ctx, api)
	refused("revoked token", err, "token revoked")
	_, err = store.SessionUser(ctx, tok)
	refused("after a suspension", err, "unknown session")
	tok, _ = store.CreateSession(ctx, u.ID)
	if err := store.DeleteSession(ctx, tok); err != nil {
		t.Fatal(err)
	}

	// Admin sessions.
	ad, err := store.CreateAdmin(ctx, "boss@fc.test", "another long passphrase")
	if err != nil {
		t.Fatal(err)
	}
	atok, _ := store.CreateAdminSession(ctx, ad.ID)
	if _, err := store.AdminSession(ctx, atok); err != nil { // positive control
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE admin_sessions SET expires_at = now() - interval '1 minute' WHERE admin_id=$1`, ad.ID)
	_, err = store.AdminSession(ctx, atok)
	refused("expired admin session", err, "session expired at")

	out := logs.String()
	for _, want := range []string{`reason=suspended`, `reason=sign-out`, "session=" + auth.HashPrefix(tok)} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{tok, api, atok} {
		if strings.Contains(out, secret) {
			t.Errorf("a token reached the log:\n%s", out)
		}
	}
}
