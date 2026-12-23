// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fodydev/fodycloud/internal/auth"
)

// A session that can't be checked (the database failed) gets a retry
// answer, never the sign-out a refused session gets.
func TestSessionUnavailable(t *testing.T) {
	rec := httptest.NewRecorder()
	if !sessionUnavailable(rec, errors.New("conn refused")) || rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("database error: %d %v", rec.Code, rec.Header())
	}
	for _, err := range []error{nil, auth.ErrUnauthenticated, fmt.Errorf("%w: session expired", auth.ErrUnauthenticated)} {
		rec := httptest.NewRecorder()
		if sessionUnavailable(rec, err) {
			t.Errorf("%v answered %d", err, rec.Code)
		}
	}
}
