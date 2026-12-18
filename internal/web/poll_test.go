// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUnchangedPollIsNoContent(t *testing.T) {
	first := httptest.NewRecorder()
	if unchanged(first, httptest.NewRequest("GET", "/x", nil), []byte("line 1\n")) || first.Code != http.StatusOK {
		t.Fatal("a first poll (no hash) must get the content")
	}
	hash := first.Header().Get(ContentHashHeader)
	if hash == "" || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v: want the content's hash, and no-store", first.Header())
	}
	again := httptest.NewRequest("GET", "/x", nil)
	again.Header.Set(ContentHashHeader, hash)
	rec := httptest.NewRecorder()
	if !unchanged(rec, again, []byte("line 1\n")) || rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("same content: %d, want an empty 204", rec.Code)
	}
	// Positive control: new content with the old hash is sent.
	rec = httptest.NewRecorder()
	if unchanged(rec, again, []byte("line 1\nline 2\n")) || rec.Header().Get(ContentHashHeader) == hash {
		t.Error("changed content was reported unchanged")
	}
}
