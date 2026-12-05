// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package monitor

import "testing"

func TestRequestDelta(t *testing.T) {
	if RequestDelta(10, 15) != 5 || RequestDelta(10, 10) != 0 {
		t.Error("normal growth")
	}
	if RequestDelta(100, 3) != 3 { // Traefik restarted: the counter started again
		t.Error("counter reset")
	}
}
