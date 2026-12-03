-- SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Regions and nodes: the servers that run student apps, grouped by place
-- (eu, et, cm…). Students choose the region of an app, FodyCloud picks the
-- node in it. Additive only: the previous release ignores the new tables
-- and columns, and its apps and deployments (node IS NULL) belong to the
-- primary node, the control plane's own server.

CREATE TABLE regions (
    name       TEXT PRIMARY KEY,                  -- eu, et, cm…
    label      TEXT NOT NULL,                     -- shown to students, e.g. "Europe (Germany)"
    -- open: new apps accepted; closed: existing apps keep running, no new ones
    status     TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE nodes (
    name          TEXT PRIMARY KEY,               -- eu-1, cm-1…
    region        TEXT NOT NULL REFERENCES regions(name),
    public_ip     TEXT NOT NULL DEFAULT '',       -- what the apps' DNS answers
    -- active: receives new apps; draining: keeps its apps, gets no new ones
    status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'draining')),
    is_primary    BOOLEAN NOT NULL DEFAULT FALSE, -- the control plane's own server
    -- SHA-256 of the agent's token (fcn_…); '' for the primary node, which
    -- has no agent
    token_hash    TEXT NOT NULL DEFAULT '',
    last_seen     TIMESTAMPTZ,                    -- last heartbeat of its agent
    agent_version TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX nodes_one_primary_idx ON nodes(is_primary) WHERE is_primary;
CREATE UNIQUE INDEX nodes_token_idx ON nodes(token_hash) WHERE token_hash <> '';

-- NULL = the primary node (apps and deployments of the previous release).
ALTER TABLE apps ADD COLUMN node TEXT REFERENCES nodes(name);
ALTER TABLE deployments ADD COLUMN node TEXT REFERENCES nodes(name);
CREATE INDEX apps_node_idx ON apps(node);
