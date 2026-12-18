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
