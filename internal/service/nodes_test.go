// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package service

import "testing"

func TestValidatePlaceName(t *testing.T) {
	for _, n := range []string{"eu", "cm-1", "et-addis-2", "main"} {
		if err := ValidatePlaceName("node", n); err != nil {
			t.Errorf("ValidatePlaceName(%q) = %v", n, err)
		}
	}
	for _, n := range []string{"", "1eu", "EU", "eu_1", "-eu", "eu.1", "averyveryverylongnodenamebeyond31"} {
		if err := ValidatePlaceName("node", n); err == nil {
			t.Errorf("ValidatePlaceName(%q) accepted", n)
		}
	}
}

func TestOnNodeTreatsNullAsPrimary(t *testing.T) {
	want := `(d.node = $2 OR (d.node IS NULL AND $2 = (SELECT name FROM nodes WHERE is_primary)))`
	if got := onNode("d.node", 2); got != want {
		t.Errorf("onNode = %s", got)
	}
}
