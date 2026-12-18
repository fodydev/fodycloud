// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/fodydev/fodycloud/internal/secretbox"
)

// The database holds students' secrets sealed with the platform's key
// (secretbox, FC_SECRETS_KEY): environment variables and the passwords of
// their databases and caches. Each value is bound to its row, so one copied
// to another app or name doesn't open.

func envContext(appID int64, key string) string {
	return "env:" + strconv.FormatInt(appID, 10) + ":" + key
}

func serviceContext(appID int64, kind string) string {
	return "service:" + strconv.FormatInt(appID, 10) + ":" + kind
}

func (s *Service) seal(plain, binding string) (string, error) {
	if s.Secrets == nil {
		return "", fmt.Errorf("no secrets key configured (FC_SECRETS_KEY)")
	}
	return s.Secrets.Seal(plain, binding)
}

func (s *Service) open(sealed, binding string) (string, error) {
	if s.Secrets == nil {
		return "", fmt.Errorf("no secrets key configured (FC_SECRETS_KEY)")
	}
	v, err := s.Secrets.Open(sealed, binding)
	if err != nil {
		return "", fmt.Errorf("%s: %w", binding, err)
	}
	return v, nil
}

// openService opens an app_services secret; volumes have none.
func (s *Service) openService(appID int64, kind, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	return s.open(sealed, serviceContext(appID, kind))
}

// ResealSecrets seals again, with the current key, the secrets sealed with
// an older one (after a key change, FC_SECRETS_KEY="<new>,<old>"), so the
// old key can then be removed. It returns how many it changed.
func (s *Service) ResealSecrets(ctx context.Context) (int, error) {
	if s.Secrets == nil {
		return 0, fmt.Errorf("no secrets key configured (FC_SECRETS_KEY)")
	}
	current := secretbox.Prefix + s.Secrets.Current() + ":%"
	n := 0
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	type stale struct {
		app        int64
		name, data string
	}
	collect := func(sql string) ([]stale, error) {
		rows, err := tx.Query(ctx, sql, current)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (stale, error) {
			var v stale
			return v, r.Scan(&v.app, &v.name, &v.data)
		})
	}
	envs, err := collect(`SELECT app_id, key, value FROM env_vars WHERE value NOT LIKE $1 FOR UPDATE`)
	if err != nil {
		return 0, err
	}
	for _, v := range envs {
		sealed, err := s.reseal(v.data, envContext(v.app, v.name))
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE env_vars SET value=$3 WHERE app_id=$1 AND key=$2`, v.app, v.name, sealed); err != nil {
			return 0, err
		}
		n++
	}
	services, err := collect(`SELECT app_id, kind, secret FROM app_services WHERE secret <> '' AND secret NOT LIKE $1 FOR UPDATE`)
	if err != nil {
		return 0, err
	}
	for _, v := range services {
		sealed, err := s.reseal(v.data, serviceContext(v.app, v.name))
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_services SET secret=$3 WHERE app_id=$1 AND kind=$2`, v.app, v.name, sealed); err != nil {
			return 0, err
		}
		n++
	}
	// The private keys of the certificates and of the ACME account
	// (certs.go).
	keys, err := collect(`SELECT 0, name, key_sealed FROM certificates WHERE key_sealed <> '' AND key_sealed NOT LIKE $1 FOR UPDATE`)
	if err != nil {
		return 0, err
	}
	for _, v := range keys {
		sealed, err := s.reseal(v.data, certContext(v.name))
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE certificates SET key_sealed=$2 WHERE name=$1`, v.name, sealed); err != nil {
			return 0, err
		}
		n++
	}
	accounts, err := collect(`SELECT 0, '', key_sealed FROM acme_account WHERE key_sealed NOT LIKE $1 FOR UPDATE`)
	if err != nil {
		return 0, err
	}
	for _, v := range accounts {
		sealed, err := s.reseal(v.data, "acme-account")
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE acme_account SET key_sealed=$1`, sealed); err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit(ctx)
}

func (s *Service) reseal(sealed, binding string) (string, error) {
	plain, err := s.open(sealed, binding)
	if err != nil {
		return "", err
	}
	return s.seal(plain, binding)
}
