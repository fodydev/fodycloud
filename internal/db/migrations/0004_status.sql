-- SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The status page (status.<domain>) and the admins' diagnostics. Additive
-- only: the previous release ignores the new tables and columns.

-- The last health report of each server (internal/health): disk, memory,
-- the apps' PostgreSQL and DNS, restart-looping apps, certificates, backups.
ALTER TABLE nodes ADD COLUMN health JSONB NOT NULL DEFAULT '{}';
ALTER TABLE nodes ADD COLUMN health_at TIMESTAMPTZ;

-- The 90-day history: how many 30-second snapshots found each component
-- operational, degraded, down or in maintenance, per day. region is '' for
-- the platform-wide components.
CREATE TABLE status_daily (
    day         DATE NOT NULL,
    region      TEXT NOT NULL,
    component   TEXT NOT NULL,
    up          INT NOT NULL DEFAULT 0,
    degraded    INT NOT NULL DEFAULT 0,
    down        INT NOT NULL DEFAULT 0,
    maintenance INT NOT NULL DEFAULT 0,
    PRIMARY KEY (day, region, component)
);

-- Incidents and maintenance windows, posted by admins and shown on the
-- status page (and as a banner to students with apps in their regions).
CREATE TABLE incidents (
    id          BIGSERIAL PRIMARY KEY,
    kind        TEXT NOT NULL CHECK (kind IN ('incident', 'maintenance')),
    title       TEXT NOT NULL,
    impact      TEXT NOT NULL CHECK (impact IN ('degraded', 'down', 'maintenance')),
    regions     TEXT[] NOT NULL DEFAULT '{}', -- empty: the whole platform
    starts_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    ends_at     TIMESTAMPTZ,                  -- planned end of a maintenance
    resolved_at TIMESTAMPTZ,
    created_by  BIGINT REFERENCES admins(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX incidents_open_idx ON incidents(starts_at) WHERE resolved_at IS NULL;

CREATE TABLE incident_updates (
    id          BIGSERIAL PRIMARY KEY,
    incident_id BIGINT NOT NULL REFERENCES incidents(id) ON DELETE CASCADE,
    status      TEXT NOT NULL CHECK (status IN ('investigating', 'identified', 'monitoring', 'resolved',
                                                'scheduled', 'in_progress', 'completed')),
    body        TEXT NOT NULL,
    created_by  BIGINT REFERENCES admins(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX incident_updates_incident_idx ON incident_updates(incident_id, id);
