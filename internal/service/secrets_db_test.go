// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
	"github.com/fodydev/fodycloud/internal/deployer"
	"github.com/fodydev/fodycloud/internal/secretbox"
)

// Students' secrets are stored sealed, open only for their own row, and the
// database refuses a plain value.
func TestSecretsAtRestDB(t *testing.T) {
	s := testDB(t)
	s.Deployer = &deployer.Deployer{AppsDomain: "apps.fodycloud.example"}
	ctx := context.Background()
	id := newApp(t, s, "vault", "")
	other := newApp(t, s, "other", "")
	var uid int64
	if err := s.DB.QueryRow(ctx, `SELECT user_id FROM apps WHERE id=$1`, id).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u := &auth.User{ID: uid, Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}
	secret := "s3cr3t-value"
	if _, err := s.SetEnv(ctx, u, "vault", map[string]*string{"API_KEY": &secret}); err != nil {
		t.Fatal(err)
	}

	var stored string
	if err := s.DB.QueryRow(ctx, `SELECT value FROM env_vars WHERE app_id=$1 AND key='API_KEY'`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, "fcs1:") || strings.Contains(stored, secret) {
		t.Fatalf("stored as %q", stored)
	}
	env, err := s.ListEnv(ctx, u, "vault", true)
	if err != nil || env["API_KEY"] != secret {
		t.Fatalf("ListEnv = %v, %v", env, err)
	}

	// Copied to another app, or under another name, it doesn't open.
	mustExec(t, s, `INSERT INTO env_vars(app_id, key, value) VALUES ($1, 'API_KEY', $2)`, other, stored)
	if _, err := s.appEnv(ctx, other); err == nil {
		t.Error("a value copied to another app opened")
	}
	mustExec(t, s, `DELETE FROM env_vars WHERE app_id=$1`, other)
	mustExec(t, s, `INSERT INTO env_vars(app_id, key, value) VALUES ($1, 'OTHER', $2)`, id, stored)
	if _, err := s.appEnv(ctx, id); err == nil {
		t.Error("a value copied under another name opened")
	}
	mustExec(t, s, `DELETE FROM env_vars WHERE app_id=$1 AND key='OTHER'`, id)

	// Plain values are refused by the database itself.
	if _, err := s.DB.Exec(ctx, `INSERT INTO env_vars(app_id, key, value) VALUES ($1, 'PLAIN', 'oops')`, id); err == nil {
		t.Error("a plain environment variable was stored")
	}
	if _, err := s.DB.Exec(ctx, `INSERT INTO app_services(app_id, kind, secret) VALUES ($1, 'valkey', 'oops')`, id); err == nil {
		t.Error("a plain service secret was stored")
	}

	// Service secrets: sealed for their app and kind, opened when read.
	sealed, err := s.seal("cache-pass", serviceContext(id, "valkey"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `INSERT INTO app_services(app_id, kind, secret) VALUES ($1, 'valkey', $2), ($1, 'volume', '')`, id, sealed)
	rows, err := s.serviceRows(ctx, id)
	if err != nil || len(rows) != 2 {
		t.Fatalf("serviceRows = %+v, %v", rows, err)
	}
	for _, r := range rows {
		if want := map[string]string{"volume": "", "valkey": "cache-pass"}[r.kind]; r.secret != want {
			t.Errorf("%s secret = %q, want %q", r.kind, r.secret, want)
		}
	}
	mustExec(t, s, `UPDATE app_services SET kind='postgres' WHERE app_id=$1 AND kind='valkey'`, id)
	if _, err := s.serviceRows(ctx, id); err == nil {
		t.Error("a cache password opened as a database's")
	}

	mustExec(t, s, `UPDATE app_services SET kind='valkey' WHERE app_id=$1 AND kind='postgres'`, id)

	// A key change: the new key first, the old one after it; ResealSecrets
	// moves every secret to the new key, after which the old one can go.
	oldKey := bytes.Repeat([]byte{7}, secretbox.KeySize) // testDB's
	newKey := bytes.Repeat([]byte{8}, secretbox.KeySize)
	if s.Secrets, err = secretbox.New(newKey, oldKey); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ResealSecrets(ctx); err != nil || n != 2 {
		t.Fatalf("ResealSecrets = %d, %v; want 2 (an env var, a cache password)", n, err)
	}
	if n, err := s.ResealSecrets(ctx); err != nil || n != 0 {
		t.Fatalf("second ResealSecrets = %d, %v; want 0", n, err)
	}
	if s.Secrets, err = secretbox.New(newKey); err != nil {
		t.Fatal(err)
	}
	if env, err := s.ListEnv(ctx, u, "vault", true); err != nil || env["API_KEY"] != secret {
		t.Fatalf("after the key change: %v, %v", env, err)
	}
	if rows, err := s.serviceRows(ctx, id); err != nil || len(rows) != 2 {
		t.Fatalf("after the key change: %+v, %v", rows, err)
	}
	// The wrong key: nothing opens, and ResealSecrets refuses.
	if s.Secrets, err = secretbox.New(bytes.Repeat([]byte{9}, secretbox.KeySize)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResealSecrets(ctx); err == nil {
		t.Error("ResealSecrets accepted secrets of an unknown key")
	}
}
