// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/fodydev/fodycloud/internal/ratelimit"
)

// Alerts from nodes.
//
// The host scripts of a node (backup.sh, health.sh) alert the admins with
// `fodycloud node notify` in the agent's container, which sends the alert
// to the control plane (POST /v1/notify); the control plane emails the
// admins, the subject prefixed with the node's name. Limited per node, so
// a looping script can't flood the admins' mailboxes.

// Notice is an alert for the admins.
type Notice struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

const (
	// NoticesPerHour is how many alerts a node may send per hour.
	NoticesPerHour   = 20
	maxNoticeBody    = 16 << 10
	maxNoticeSubject = 200
)

func (h *Hub) notify(w http.ResponseWriter, r *http.Request, node string) {
	var n Notice
	if err := json.NewDecoder(io.LimitReader(r.Body, 6*maxNoticeBody)).Decode(&n); err != nil {
		http.Error(w, "invalid notice", http.StatusBadRequest)
		return
	}
	subject := strings.Join(strings.Fields(n.Subject), " ") // one line
	if subject == "" {
		http.Error(w, "a notice needs a subject", http.StatusBadRequest)
		return
	}
	if len(subject) > maxNoticeSubject {
		subject = strings.ToValidUTF8(subject[:maxNoticeSubject], "")
	}
	body := n.Body
	if len(body) > maxNoticeBody {
		body = strings.ToValidUTF8(body[:maxNoticeBody], "") + "\n[cut]"
	}
	h.mu.Lock()
	if h.notices == nil {
		h.notices = ratelimit.New(NoticesPerHour, time.Hour)
	}
	lim := h.notices
	h.mu.Unlock()
	if ok, wait := lim.Allow(node); !ok {
		ratelimit.TooMany(w, wait, "too many notices from this node")
		return
	}
	h.Notify(r.Context(), "["+node+"] "+subject, body)
	w.WriteHeader(http.StatusNoContent)
}

// Notify sends an alert for the admins to the control plane.
func (a *Agent) Notify(ctx context.Context, n Notice) error {
	body, err := json.Marshal(n)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := a.post(rctx, "/v1/notify", "application/json", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("notify: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
