// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package mail

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestMessage(t *testing.T) {
	msg := string(Message("FodyCloud <no-reply@fc.cm>", "a@b.cm", "Héllo", "line1\nline2", time.Unix(0, 0).UTC()))
	for _, want := range []string{"From: FodyCloud <no-reply@fc.cm>\r\n", "To: a@b.cm\r\n", "Subject: =?utf-8?q?H=C3=A9llo?=\r\n",
		"Content-Type: text/plain; charset=utf-8\r\n", "\r\n\r\nline1\r\nline2"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
}

func TestTemplatesRender(t *testing.T) {
	data := map[string]any{"URL": "https://x/verify?t=1", "Plan": "student", "When": "in 7 days", "Until": "2027-01-01",
		"Reason": "spam", "App": "blog", "Subject": "s", "Body": "b", "Provider": "GitHub", "Username": "octocat"}
	for _, name := range []string{"verify", "reset", "plan-expiring", "plan-expired", "plan-granted", "banned", "app-stopped-abuse", "admin-alert",
		"forge-connected", "forge-disconnected"} {
		var sb strings.Builder
		if err := templates.ExecuteTemplate(&sb, name, data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.HasPrefix(strings.TrimLeft(sb.String(), "\n"), "Subject: ") {
			t.Errorf("%s: first line must be the subject", name)
		}
	}
}

func TestBandwidthWarning(t *testing.T) {
	for level, want := range map[int]string{80: "used 80% of its monthly bandwidth", 100: "used its monthly bandwidth"} {
		var sb strings.Builder
		data := map[string]any{"App": "blog", "Level": level, "Used": "8 GB", "Limit": "10 GB", "Plan": "free", "Reset": "1 January 2027", "URL": "u"}
		if err := templates.ExecuteTemplate(&sb, "bandwidth-warning", data); err != nil {
			t.Fatal(err)
		}
		if first, _, _ := strings.Cut(sb.String(), "\n"); !strings.HasSuffix(first, want) {
			t.Errorf("level %d: subject %q", level, first)
		}
	}
}

func TestQueueRejectsHeaderInjection(t *testing.T) {
	m := &Mailer{Cfg: Config{Host: "smtp.example"}, Log: slog.Default()}
	if err := m.Queue(context.Background(), "a@b.cm\r\nBcc: x@y", "s", "b"); err == nil {
		t.Fatal("header injection accepted")
	}
}

func TestBareAddress(t *testing.T) {
	if got := bareAddress("FodyCloud <no-reply@fc.cm>"); got != "no-reply@fc.cm" {
		t.Errorf("got %q", got)
	}
}

// The policy update and the admin's move read right in both their forms.
func TestNoticeTemplates(t *testing.T) {
	render := func(name string, data map[string]any) string {
		t.Helper()
		var sb strings.Builder
		if err := templates.ExecuteTemplate(&sb, name, data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return strings.TrimLeft(sb.String(), "\n")
	}
	links := map[string]any{"Date": "4 January 2027", "Changes": "https://x/legal/changes", "Terms": "https://x/legal/terms", "Privacy": "https://x/legal/privacy"}
	links["Pending"] = true
	if got := render("policy-update", links); !strings.HasPrefix(got, "Subject: FodyCloud's terms and privacy policy change on 4 January 2027\n") ||
		!strings.Contains(got, "They apply from 4 January 2027;") || !strings.Contains(got, "What changed: https://x/legal/changes") {
		t.Errorf("policy-update (pending):\n%s", got)
	}
	links["Pending"] = false
	if got := render("policy-update", links); !strings.Contains(got, "changed on 4 January 2027") || !strings.Contains(got, "They applied from") {
		t.Errorf("policy-update (in effect):\n%s", got)
	}
	got := render("app-moved-by-admin", map[string]any{"App": "blog", "Region": "Cameroon", "Stops": true})
	if !strings.HasPrefix(got, "Subject: Your FodyCloud app blog is moving to another server\n") ||
		!strings.Contains(got, "Cameroon region (for example to empty a server under maintenance). It stops\nwhile") {
		t.Errorf("app-moved-by-admin (stops):\n%s", got)
	}
	got = render("app-moved-by-admin", map[string]any{"App": "blog", "Region": "Cameroon", "Stops": false})
	if !strings.Contains(got, "maintenance). It keeps answering") {
		t.Errorf("app-moved-by-admin (no stop):\n%s", got)
	}
}
