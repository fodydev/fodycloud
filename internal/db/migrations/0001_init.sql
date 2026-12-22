-- SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- FodyCloud schema. Pre-production: edit this file directly and recreate
-- the database (the maintainer says when a change may break the previous
-- version). Once FodyCloud runs in production, each change goes in a new
-- numbered file (0002_…) and applied files are never edited.

-- ---------------------------------------------------------------------------
-- Regions and nodes: the servers that run student apps, grouped by place
-- (eu, et, cm…). Students choose the region of an app, FodyCloud picks the
-- node in it.
-- ---------------------------------------------------------------------------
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
    -- The last health report of the server (internal/health): disk, memory,
    -- the apps' PostgreSQL and DNS, restart-looping apps, certificates, backups.
    health        JSONB NOT NULL DEFAULT '{}',
    health_at     TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX nodes_one_primary_idx ON nodes(is_primary) WHERE is_primary;
CREATE UNIQUE INDEX nodes_token_idx ON nodes(token_hash) WHERE token_hash <> '';

-- ---------------------------------------------------------------------------
-- Students
-- ---------------------------------------------------------------------------
CREATE TABLE users (
    id                BIGSERIAL PRIMARY KEY,
    email             TEXT NOT NULL UNIQUE,
    password_hash     TEXT NOT NULL,
    email_verified_at TIMESTAMPTZ,
    banned_at         TIMESTAMPTZ,
    ban_reason        TEXT NOT NULL DEFAULT '',
    -- Acceptance of the terms of service and acceptable-use policy at
    -- sign-up (NULL for accounts created through the admin CLI).
    terms_accepted_at TIMESTAMPTZ,
    terms_version     TEXT NOT NULL DEFAULT '',
    -- The last policy version the student was emailed about ('' = none).
    policy_mailed_version TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Dashboard sessions; only hashes are stored.
CREATE TABLE sessions (
    token_hash TEXT PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX sessions_user_idx ON sessions(user_id);

-- Students' API tokens (fc_…); only hashes are stored.
CREATE TABLE api_tokens (
    id           BIGSERIAL PRIMARY KEY,
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    prefix       TEXT NOT NULL,           -- first characters, shown in the UI
    scopes       TEXT[] NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ
);
CREATE INDEX api_tokens_user_idx ON api_tokens(user_id);

-- Single-use email links (verification, password reset, email change); only
-- hashes are stored.
CREATE TABLE email_tokens (
    token_hash TEXT PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    purpose    TEXT NOT NULL CHECK (purpose IN ('verify', 'reset', 'email')),
    new_email  TEXT NOT NULL DEFAULT '',  -- purpose 'email': the address to switch to
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX email_tokens_user_idx ON email_tokens(user_id);

-- Forge accounts (GitHub, GitLab, Codeberg) linked to students. issuer is
-- the forge instance's base URL (GitLab and Codeberg can be self-hosted),
-- subject its numeric account ID. Accounts created through a forge have no
-- password: users.password_hash = '' never matches.
CREATE TABLE user_identities (
    id         BIGSERIAL PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider   TEXT NOT NULL,              -- github | gitlab | codeberg
    issuer     TEXT NOT NULL,
    subject    TEXT NOT NULL,
    username   TEXT NOT NULL DEFAULT '',   -- at the last sign-in, for display
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (issuer, subject),
    UNIQUE (user_id, provider)
);

-- Sign-ups through a forge that wait for the student to accept the terms;
-- only the hash of the browser's token is stored. Short-lived.
CREATE TABLE oauth_signups (
    token_hash TEXT PRIMARY KEY,
    provider   TEXT NOT NULL,
    issuer     TEXT NOT NULL,
    subject    TEXT NOT NULL,
    username   TEXT NOT NULL DEFAULT '',
    email      TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);

-- ---------------------------------------------------------------------------
-- Admins: separate accounts, never students (an email is one or the other,
-- enforced by internal/auth).
-- ---------------------------------------------------------------------------
CREATE TABLE admins (
    id            BIGSERIAL PRIMARY KEY,
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE admin_sessions (
    token_hash TEXT PRIMARY KEY,
    admin_id   BIGINT NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX admin_sessions_admin_idx ON admin_sessions(admin_id);

-- Admin API tokens (fca_…), only valid on /v1/admin.
CREATE TABLE admin_tokens (
    id           BIGSERIAL PRIMARY KEY,
    admin_id     BIGINT NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ
);
CREATE INDEX admin_tokens_admin_idx ON admin_tokens(admin_id);

-- ---------------------------------------------------------------------------
-- Plans: assigned by admins only (no online payment yet).
-- ---------------------------------------------------------------------------
CREATE TABLE subscriptions (
    user_id     BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    plan        TEXT NOT NULL,
    valid_until TIMESTAMPTZ,              -- NULL = never expires
    assigned_by BIGINT REFERENCES admins(id) ON DELETE SET NULL, -- NULL = CLI or system
    note        TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Audit log of every plan change.
CREATE TABLE plan_changes (
    id          BIGSERIAL PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    old_plan    TEXT NOT NULL,
    new_plan    TEXT NOT NULL,
    valid_until TIMESTAMPTZ,
    changed_by  BIGINT REFERENCES admins(id) ON DELETE SET NULL, -- NULL = CLI or system (expiry)
    note        TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Plans granted without an admin: to the accounts whose verified email is at
-- a school's domain (or one of its subdomains), or by a partner code. A grant
-- only applies to an account on the default plan, until valid_until.
CREATE TABLE plan_grants (
    id          BIGSERIAL PRIMARY KEY,
    kind        TEXT NOT NULL CHECK (kind IN ('domain', 'code')),
    value       TEXT NOT NULL,             -- the lower-cased domain, or the code's SHA-256 (hex), never the code
    hint        TEXT NOT NULL DEFAULT '',  -- a code's first characters, to recognise it in lists
    plan        TEXT NOT NULL,
    valid_until TIMESTAMPTZ NOT NULL,
    max_uses    INTEGER CHECK (max_uses > 0), -- NULL = unlimited
    uses        INTEGER NOT NULL DEFAULT 0,
    note        TEXT NOT NULL DEFAULT '',
    created_by  BIGINT REFERENCES admins(id) ON DELETE SET NULL, -- NULL = CLI
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    disabled_at TIMESTAMPTZ
);
-- One active grant per domain (a disabled one can be replaced); codes are unique.
CREATE UNIQUE INDEX plan_grants_active_idx ON plan_grants(kind, value) WHERE disabled_at IS NULL;

-- One plan-expiry reminder of each kind per subscription period.
CREATE TABLE reminders_sent (
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL,
    valid_until TIMESTAMPTZ NOT NULL,
    sent_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, kind, valid_until)
);

-- ---------------------------------------------------------------------------
-- Apps and deployments
-- ---------------------------------------------------------------------------
CREATE TABLE apps (
    id                    BIGSERIAL PRIMARY KEY,
    user_id               BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name                  TEXT NOT NULL UNIQUE,  -- also the subdomain
    repo_url              TEXT NOT NULL,
    branch                TEXT NOT NULL,
    -- detecting|review|building|running|sleeping|stopped|failed
    status                TEXT NOT NULL DEFAULT 'detecting',
    -- The stack, confirmed by the student after the analysis (or given
    -- explicitly through the API/MCP). See internal/stacks.
    stack_language        TEXT NOT NULL DEFAULT '',
    stack_framework       TEXT NOT NULL DEFAULT '',
    stack_version         TEXT NOT NULL DEFAULT '',  -- '' = automatic
    build_command         TEXT NOT NULL DEFAULT '',
    start_command         TEXT NOT NULL DEFAULT '',
    publish_dir           TEXT NOT NULL DEFAULT '',  -- static stacks, relative to root_dir
    root_dir              TEXT NOT NULL DEFAULT '',  -- working directory; '' = repository root
    health_path           TEXT NOT NULL DEFAULT '',  -- HTTP path checked before a deploy goes live; '' = off
    -- The app's memory, one of its plan's sizes (plans.Plan.Sizes); its CPU
    -- share follows. '' = the plan's most. Apps not stopped share the plan's
    -- memory_total (service/budget.go).
    memory                TEXT NOT NULL DEFAULT '',
    stack_confirmed       BOOLEAN NOT NULL DEFAULT FALSE,
    detection             JSONB,                     -- last analysis result
    last_request_at       TIMESTAMPTZ,               -- last visit seen by the monitor
    abandon_warned_at     TIMESTAMPTZ,               -- "will be stopped" email sent (abandoned apps)
    -- The last bandwidth warning sent (service/bandwidth.go): its month
    -- ('2026-12', UTC) and level (80 or 100% of the plan's bandwidth_monthly).
    bandwidth_warned      TEXT NOT NULL DEFAULT '',
    current_deployment_id BIGINT,
    -- The server the app runs on (the primary's row for the control plane's
    -- own server). ON UPDATE CASCADE: renaming the primary (FC_NODE_NAME)
    -- keeps its apps.
    node                  TEXT NOT NULL REFERENCES nodes(name) ON UPDATE CASCADE,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX apps_user_idx ON apps(user_id);
CREATE INDEX apps_node_idx ON apps(node);

-- Deployments double as the job queue (status = 'queued').
CREATE TABLE deployments (
    id          BIGSERIAL PRIMARY KEY,
    app_id      BIGINT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL,            -- detect | build | restart | rollback | move
    -- queued|building|deploying|running|superseded|done|failed|cancelled
    status      TEXT NOT NULL DEFAULT 'queued',
    commit_sha  TEXT NOT NULL DEFAULT '',
    image       TEXT NOT NULL DEFAULT '', -- set before deploy; preset for restart/rollback
    log         TEXT NOT NULL DEFAULT '',  -- the last 1 MiB of output
    log_size    BIGINT NOT NULL DEFAULT 0, -- characters ever written (offsets of live followers)
    -- The last 200 lines (64 KiB) this version printed before a later one
    -- replaced it; kept for the app's last KeptRuntimeTails versions only.
    runtime_log_tail TEXT NOT NULL DEFAULT '',
    error       TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at  TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    node        TEXT NOT NULL REFERENCES nodes(name) ON UPDATE CASCADE, -- the server that runs the job
    -- Moves (service/move.go): the job runs on the new server (node) and
    -- copies the app from from_node. cleaned_at: when the server the move
    -- left a copy on was emptied (the old one after a move, the new one
    -- after a failed move; NULL: still to do, retried).
    from_node   TEXT REFERENCES nodes(name) ON UPDATE CASCADE,
    cleaned_at  TIMESTAMPTZ
);
CREATE INDEX deployments_app_idx ON deployments(app_id, id DESC);
CREATE INDEX deployments_queue_idx ON deployments(id) WHERE status = 'queued';
CREATE INDEX deployments_move_cleanup_idx ON deployments(id)
    WHERE kind = 'move' AND cleaned_at IS NULL;
-- One move at a time per app: a second one would run from the server the
-- first emptied, and its failure would empty the server the app runs on.
CREATE UNIQUE INDEX deployments_one_move_idx ON deployments(app_id)
    WHERE kind = 'move' AND status IN ('queued', 'building', 'deploying');

ALTER TABLE apps ADD CONSTRAINT apps_current_deployment_fk
    FOREIGN KEY (current_deployment_id) REFERENCES deployments(id) ON DELETE SET NULL;

-- Per-app metrics sampled by the monitor: one row per minute (kept 7 days),
-- rolled up into one row per hour (kept 30 days).
CREATE TABLE app_metrics (
    app_id       BIGINT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    resolution   TEXT NOT NULL CHECK (resolution IN ('minute', 'hour')),
    ts           TIMESTAMPTZ NOT NULL,     -- start of the minute or hour
    cpu_percent  REAL NOT NULL,            -- of one CPU (100 = one full core)
    memory_bytes BIGINT NOT NULL,
    requests     INT NOT NULL,             -- requests during the period
    egress_bytes BIGINT NOT NULL DEFAULT 0, -- bytes sent by the app during the period
    PRIMARY KEY (app_id, resolution, ts)
);

-- value: sealed with the platform's key (internal/secretbox), never plain.
CREATE TABLE env_vars (
    app_id BIGINT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    key    TEXT NOT NULL,
    value  TEXT NOT NULL CHECK (value LIKE 'fcs1:%'),
    PRIMARY KEY (app_id, key)
);

CREATE TABLE domains (
    id         BIGSERIAL PRIMARY KEY,
    app_id     BIGINT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    hostname   TEXT NOT NULL UNIQUE,
    verified   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ---------------------------------------------------------------------------
-- Certificates the control plane gets itself (internal/acme,
-- service/certs.go): the wildcard of the apps' names (DNS-01, through the
-- apps DNS) and the verified custom domains (HTTP-01). One queue: a row is
-- due at next_attempt_at, issued or not; renewals come back the same way.
CREATE TABLE certificates (
    name            TEXT PRIMARY KEY,         -- the first name: *.apps.<domain>, or the custom domain
    kind            TEXT NOT NULL CHECK (kind IN ('wildcard', 'custom')),
    names           TEXT[] NOT NULL,          -- every name of the certificate
    domain_id       BIGINT UNIQUE REFERENCES domains(id) ON DELETE CASCADE, -- custom only
    status          TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'issued')),
    cert_pem        TEXT NOT NULL DEFAULT '',
    key_sealed      TEXT NOT NULL DEFAULT '' CHECK (key_sealed = '' OR key_sealed LIKE 'fcs1:%'),
    not_after       TIMESTAMPTZ,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    attempts        INT NOT NULL DEFAULT 0,   -- failures since the last success
    last_error      TEXT NOT NULL DEFAULT '',
    rate_limited    BOOLEAN NOT NULL DEFAULT FALSE, -- waiting for the CA's limit, not for a fix
    issued_at       TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((kind = 'custom') = (domain_id IS NOT NULL))
);
CREATE INDEX certificates_due_idx ON certificates(next_attempt_at);

-- The ACME account (one), its key sealed like students' secrets.
CREATE TABLE acme_account (
    id         INT PRIMARY KEY CHECK (id = 1),
    directory  TEXT NOT NULL,
    key_sealed TEXT NOT NULL CHECK (key_sealed LIKE 'fcs1:%'),
    url        TEXT NOT NULL DEFAULT ''
);

-- Each order sent to the CA, to stay under its limits (service/certs.go).
CREATE TABLE acme_orders (
    id         BIGSERIAL PRIMARY KEY,
    registered TEXT NOT NULL,                 -- the registered domain (public suffix + 1)
    ok         BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX acme_orders_created_idx ON acme_orders(created_at);

-- Storage and databases of an app: a persistent volume (/data), a managed
-- PostgreSQL database and a Valkey cache, at most one of each. The secret is
-- the database or cache password, injected into the app's environment,
-- sealed with the platform's key (internal/secretbox); '' for a volume.
CREATE TABLE app_services (
    app_id          BIGINT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL CHECK (kind IN ('volume', 'postgres', 'valkey')),
    secret          TEXT NOT NULL DEFAULT '' CHECK (secret = '' OR secret LIKE 'fcs1:%'),
    size_bytes      BIGINT NOT NULL DEFAULT 0,   -- last measured usage
    measured_at     TIMESTAMPTZ,
    read_only_since TIMESTAMPTZ,                 -- postgres over its size limit
    blocked_since   TIMESTAMPTZ,                 -- postgres far over the limit: connections refused
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, kind)
);

-- ---------------------------------------------------------------------------
-- Abuse protection and email
-- ---------------------------------------------------------------------------
CREATE TABLE banned_repos (
    repo_url   TEXT PRIMARY KEY,           -- canonical https://host/path.git
    reason     TEXT NOT NULL DEFAULT '',
    banned_by  BIGINT REFERENCES admins(id) ON DELETE SET NULL, -- NULL = CLI
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE abuse_flags (
    id          BIGSERIAL PRIMARY KEY,
    app_id      BIGINT REFERENCES apps(id) ON DELETE SET NULL,
    app_name    TEXT NOT NULL,
    user_id     BIGINT REFERENCES users(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL,             -- cpu | bandwidth
    detail      TEXT NOT NULL DEFAULT '',
    action      TEXT NOT NULL DEFAULT '',  -- e.g. 'stopped'
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ
);
CREATE INDEX abuse_flags_open_idx ON abuse_flags(created_at DESC) WHERE resolved_at IS NULL;

-- Outbound email queue: requests never wait for SMTP.
CREATE TABLE email_outbox (
    id              BIGSERIAL PRIMARY KEY,
    to_addr         TEXT NOT NULL,
    subject         TEXT NOT NULL,
    body            TEXT NOT NULL,
    attempts        INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at         TIMESTAMPTZ,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX email_outbox_pending_idx ON email_outbox(next_attempt_at) WHERE sent_at IS NULL;

-- ---------------------------------------------------------------------------
-- Status page (status.<domain>) and policy announcements
-- ---------------------------------------------------------------------------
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

-- New versions of the policies (service/legal.go): when each version was
-- first announced on this platform and when it applies (30 days later when
-- students had accepted an earlier one; at once otherwise).
CREATE TABLE legal_announcements (
    version      TEXT PRIMARY KEY,
    announced_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_at TIMESTAMPTZ NOT NULL
);
