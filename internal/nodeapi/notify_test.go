// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A node's alert reaches the admins with its name in the subject, cut to a
// line and a size, at most NoticesPerHour times an hour; another token
// can't send one.
func TestNodeNotices(t *testing.T) {
	var mu sync.Mutex
	type mail struct{ subject, body string }
	var sent []mail
	h := &Hub{Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth: func(_ context.Context, tok string) (string, error) {
			if tok == "fcn_good" {
				return "et-1", nil
			}
			return "", errors.New("unknown token")
		},
		Notify: func(_ context.Context, subject, body string) {
			mu.Lock()
			sent = append(sent, mail{subject, body})
			mu.Unlock()
		}}
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	ctx := context.Background()
	a := &Agent{URL: srv.URL, Token: "fcn_good"}

	if err := a.Notify(ctx, Notice{Subject: "Backup failed\non et-1", Body: strings.Repeat("x", maxNoticeBody+10)}); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0].subject != "[et-1] Backup failed on et-1" {
		t.Fatalf("sent %+v", sent)
	}
	if !strings.HasSuffix(sent[0].body, "\n[cut]") || len(sent[0].body) > maxNoticeBody+10 {
		t.Errorf("the body wasn't cut: %d bytes", len(sent[0].body))
	}
	if err := a.Notify(ctx, Notice{Subject: "  "}); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("a notice without a subject: %v", err)
	}
	bad := &Agent{URL: srv.URL, Token: "fcn_bad"}
	if err := bad.Notify(ctx, Notice{Subject: "hi"}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("an unknown token sent a notice: %v", err)
	}
	for i := 1; i < NoticesPerHour; i++ {
		if err := a.Notify(ctx, Notice{Subject: "again"}); err != nil {
			t.Fatalf("notice %d: %v", i+1, err)
		}
	}
	if err := a.Notify(ctx, Notice{Subject: "one too many"}); err == nil || !strings.Contains(err.Error(), "429") {
		t.Errorf("notice %d: %v, want 429", NoticesPerHour+1, err)
	}
	if len(sent) != NoticesPerHour {
		t.Errorf("%d notices emailed, want %d", len(sent), NoticesPerHour)
	}
}
