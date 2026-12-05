-- SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Moving an app to another server: a deployment of kind 'move' runs on the
-- new server (node) and copies the app from from_node. Additive: the
-- previous release ignores both columns (roll back with no move running).
ALTER TABLE deployments ADD COLUMN from_node TEXT REFERENCES nodes(name);
-- When the server a move left a copy on was emptied: the old one after a
-- move, the new one after a failed move (NULL: still to do, retried).
ALTER TABLE deployments ADD COLUMN cleaned_at TIMESTAMPTZ;
CREATE INDEX deployments_move_cleanup_idx ON deployments(id)
    WHERE kind = 'move' AND cleaned_at IS NULL;
