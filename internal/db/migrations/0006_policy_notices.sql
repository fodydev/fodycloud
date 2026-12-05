-- SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Announcing new versions of the policies (service/legal.go): when each
-- version was first announced on this platform and when it applies (30 days
-- later when students had accepted an earlier one; at once otherwise).
-- Additive: the previous release ignores both.
CREATE TABLE legal_announcements (
    version      TEXT PRIMARY KEY,
    announced_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_at TIMESTAMPTZ NOT NULL
);
-- The last version the student was emailed about ('' = none).
ALTER TABLE users ADD COLUMN policy_mailed_version TEXT NOT NULL DEFAULT '';
