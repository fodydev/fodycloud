# Upgrades

This page deploys a new version of FodyCloud, or a configuration change, to a running platform.

## Deploy a new version

FodyCloud is released as version tags (`v0.3.0`), listed on the repository's
[releases page](https://github.com/fodydev/fodycloud/releases) with their changes. Read the
[upgrade notes](#upgrade-notes) of every version between yours and the new one first.

On your computer, in your clone of the repository:

```bash
git fetch --tags
git checkout v0.3.0           # the version to deploy
tofu -chdir=terraform plan    # shows terraform_data.provision being replaced
tofu -chdir=terraform apply
```

Running `main` instead of a release gets you fixes sooner, with less testing.

`tofu apply` ships the new source and configuration and runs `bootstrap.sh` again. The script is
idempotent: it rebuilds the control-plane image when the source changed, recreates only the
services whose configuration changed, and applies database migrations when the control plane
starts.

What students notice:

- the dashboard, API and MCP are unavailable for a few seconds while the control plane restarts;
- **running apps keep serving**: app containers aren't restarted;
- builds in progress fail and are marked as interrupted; students redeploy them.

## Change the configuration

Edit `terraform.tfvars` (plans, SMTP, backups, limits…) and run `tofu apply`. The same rules
apply: only what changed is reloaded.

New limits in `plans` reach a running app at its next deploy or restart, or when an admin
changes that student's plan; apps aren't restarted for you.

## Database migrations

The control plane applies the SQL files of `internal/db/migrations/` in order at startup, each
once, in a transaction: a failed migration changes nothing and the control plane doesn't start.

From `v0.1.0` on, upgrades migrate your database **in place**:

- migrations only move forward and keep your data; a released migration is never edited;
- a new version's schema still works with the previous version's control plane, so you can go
  back to it (`git checkout <old tag>` and `tofu apply`) without restoring the database. The
  [upgrade notes](#upgrade-notes) say so when a version is an exception, or when going back needs
  a step of its own.

## Before upgrading a real platform

1. Run a backup and check it: `systemctl start fodycloud-backup.service`
   (see [Backups](backups-and-restore.md#check-that-backups-work)).
2. Read the [upgrade notes](#upgrade-notes) and the release notes since your version (or
   `git log <old>..<new>`).
3. Upgrade a test platform first, for example the QEMU VM described in
   [CONTRIBUTING.md](../../CONTRIBUTING.md).

## Upgrade notes

Versions follow [semantic versioning](https://semver.org). Before `v1.0.0`, a minor version
(`v0.3.0`) can add or change settings; a patch version (`v0.3.1`) only fixes bugs. Each version that needs something from you is listed here, newest first: new or
renamed `terraform.tfvars` settings, manual steps, and database changes.

### Next version (unreleased)

- **New, optional: sign-in with GitHub, GitLab or Codeberg.** Off unless you set the new
  `oauth_github`, `oauth_gitlab` or `oauth_codeberg` variables; with your current
  `terraform.tfvars`, nothing changes for students. See
  [Sign-in with GitHub, GitLab or Codeberg](forge-sign-in.md).
- **Database:** migration `0002_oauth` adds two tables (`user_identities`, `oauth_signups`) and
  changes no existing table. Going back to `v0.1.0` works on the migrated database; students who
  signed up with a forge then have no way to log in until you upgrade again.
- **Going back to `v0.1.0`:** first run `rm -rf /opt/fodycloud/src` on the server, then
  `tofu apply` from `v0.1.0`. `v0.1.0` unpacks its source over the newer one without removing
  the newer files, and its control plane then fails to build. From this version on, provisioning
  removes them itself.
- **Privacy policy:** a paragraph about forge accounts, and a new version (`2026-11-26`). If
  you edited `docs/legal/privacy.md`, merge the change, and add the paragraph before you turn a
  forge on.
- **New, optional: `region`.** Names the server's region and node (default: region `main`,
  node `main-1`). It prepares hosting apps on several servers; with one server, nothing changes
  for students.
- **Database:** migration `0003_regions` adds two tables (`regions`, `nodes`) and a nullable
  `node` column to `apps` and `deployments`. Existing apps keep `node` empty, which means the
  control plane's own server. Going back to the previous version works on the migrated
  database: it ignores the new tables and columns, and runs every app on its server as before.
- **New, optional: `nodes`.** Other servers that run apps in their own region, through the
  node agent (see [Install](install.md)). With `nodes` empty, nothing changes. When you add
  nodes, also add the `nodes.<domain>` record that `tofu output dns_records` lists.
- **`compose.yaml` uses profiles:** `.env` now sets `COMPOSE_PROFILES=control` on this server.
  Run `docker compose` commands from `/opt/fodycloud` as before: they read `.env`.
- **New API field:** `region` on `POST /v1/apps` and on every app. An app created without it
  stays on this server.
- **The control-plane image now includes mise** (MIT), the tool Railpack runs to resolve
  language versions. Servers no longer download it from GitHub at their first analysis, which
  failed on slow links. Analyses and builds still need outgoing HTTPS to look up versions and
  install packages. When they can't reach it, the analysis now fails with a clear message
  instead of "We couldn't detect how to build this repository".
- **New: the apps' DNS (`apps_dns`), needed with `nodes`.** Every server answers DNS for
  `apps.<domain>`, so an app's name leads to the server it runs on. It's on by itself when
  `nodes` isn't empty, and off on a single server, where nothing changes. With nodes:
  - replace the `*.apps.<domain>` record by the `NS` and `ns-<node>` records that
    `tofu output dns_records` lists (see
    [Apps on several servers](addresses-and-tls.md#apps-on-several-servers));
  - port 53 (UDP and TCP) opens on every server;
  - `acme_dns_provider` can't be used any more: `tofu apply` refuses it, and app names get one
    HTTP-01 certificate each.
- Custom domains of an app on a node: the instructions give that node's address for an apex `A`
  record.
- **Students choose the region of an app** on platforms with several regions: a **Region**
  field in the dashboard (preselecting the closest region, timed from the student's browser
  against `<node>.ping.apps.<domain>`), `GET /v1/regions` and the MCP tool `list_regions`.
  With a single region nothing changes on the students' pages.
- **Admins close regions and drain servers** from the admin panel's new **Regions and
  servers** card, the admin API (`GET /v1/admin/nodes`, `PUT /v1/admin/regions/{name}`,
  `PUT /v1/admin/nodes/{name}`) and the CLI (`admin nodes`, `set-region`, `set-node`, see
  [Admin CLI](admin-cli.md#regions-and-servers)).
- **Privacy policy:** a sentence about regions and the latency test. If you edited
  `docs/legal/privacy.md`, merge it.
- **New, optional: a public status page (`status_page`).** Off by default. When you turn it on,
  add the `status.<domain>` record that `tofu output dns_records` lists; with `apps_dns`, every
  other server also serves a copy at `<node>.status.apps.<domain>` (no record needed). See
  [Addresses, DNS and certificates](addresses-and-tls.md#status-page).
- **New in the admin panel, always on:** a **Status** page with each server's health (disk,
  memory, DNS, the apps' PostgreSQL, certificates, last backup), stuck jobs and the email
  outbox, and the incident and maintenance posts students see. Admin API:
  `GET /v1/admin/status`, `GET|POST /v1/admin/incidents`, `POST /v1/admin/incidents/{id}/updates`.
  Public: `GET /v1/status`; MCP: `platform_status`.
- **Host files:** `backup.sh` and `health.sh` write the last backup time and the earliest
  certificate expiry to `/var/lib/fodycloud-host`, mounted read-only into the control plane
  and the node agents. Until the first nightly backup after the upgrade, **Backups** shows
  **No data**.
- **Database:** migration `0004_status` adds the `health` and `health_at` columns to `nodes`
  and three tables (`status_daily`, `incidents`, `incident_updates`). Going back to the previous
  version works on the migrated database: it ignores them.
- **Node agents** send a health report every minute. Agents of an older version don't: their
  servers show "no health report yet" in the admin **Status** page until you upgrade them, and
  their region's **Databases** and **Backups** show **No data**.
- **New: moving apps between regions.** Students move their apps from the app's **Region** card
  (API `POST /v1/apps/{name}/move`, MCP `move_app`); admins move any app to any active server
  (panel, `POST /v1/admin/apps/{name}/move`, `fodycloud admin move-app`; no hourly limit for admins). The data travels in
  2 MB chunks through the control plane, in memory, never on its disk. `FC_MOVE_TIMEOUT`
  (default `30m`) bounds the copy. **Upgrade every node agent with the control plane:** an older
  agent refuses the move ("unknown operation"), and the app stays where it was.
- **Database:** migration `0005_moves` adds the `from_node` and `cleaned_at` columns to
  `deployments`. Going back to the previous version works on the migrated database, provided no
  move is running: it ignores them, and shows past moves as deployments of kind `move`.
- **New: certificates Traefik failed to get are requested again.** Traefik requests a
  certificate once, when a name appears; if that request fails (the server was restarting, the
  name's DNS pointed elsewhere), the name kept Traefik's default certificate until something
  else changed on that server. Now the control plane and each node agent check their server's
  names (apps, sites, latency probe, status copy; never students' custom domains) and, after
  `cert_retry_after` (new variable, default `15m`) without a certificate, make Traefik request
  them again by rewriting `traefik/dynamic/fodycloud-cert-retry.yml`. The control plane and the
  agents now mount `traefik/dynamic` writable.
- **New: every server backs up off-site.** With `backup_s3_*` set, each node now copies its
  apps' databases and volumes to its own restic repository every night, in
  `<backup_s3_bucket>/nodes/<node>` or in its own storage (`node_backup_s3`, new variable), with
  its own generated password. **After the upgrade, store the new passwords**
  (`tofu output -json node_restic_passwords`) with `restic_password`. The main server's
  repository, password and snapshots don't change. A node's backup and health alerts now reach
  the admins (through its agent: upgrade the agents with the control plane). The `backups` output
  is now a map, one entry per server.
- `tofu plan` shows `terraform_data.provision` and each `terraform_data.node_provision` being
  replaced, and one `random_password.node_restic` created per node.
- **New policies (version `2026-12-05`), announced to students for you.** The terms of service
  and the privacy policy now cover regions, moves, the status page and backups per region; the
  new **What changed** page (`/legal/changes`) summarises them, and the previous texts stay
  readable (`/legal/terms-2026-11-26`…). Within a minute of starting, the control plane records
  the announcement: the new texts apply **30 days later** (the date on the policies is that
  one), every student with a confirmed address gets one email (50 a minute), and the dashboard
  shows a banner until they select **Got it**. Students who sign up meanwhile accept the new
  texts. If you edited `docs/legal/`, merge the changes **before** upgrading: the announcement
  is made once per version. A new platform has nothing to announce: its policies apply at once.
- **Admins' moves email the student.** Moving an app from the admin panel or the CLI now tells
  its owner, as the terms say.
- **Database:** migration `0006_policy_notices` adds the `legal_announcements` table and the
  `policy_mailed_version` column to `users`. Going back to the previous version works; it
  ignores both, and shows the date in its code on the policies.
- **Fixed: a change to `plans`, `nodes` or a region's label alone now applies.** The control
  plane reads them at startup, and `tofu apply` didn't restart it when nothing else changed; it
  does now (a few seconds without the dashboard).
- **Fixed:** deleting an account now removes what earlier moves left on other servers, and is
  refused while one of its apps is moving; a move no longer rebuilds a repository banned since;
  a move whose commit can't be fetched because the forge is unreachable no longer says the
  commit is gone; and a node agent running its maximum number of operations no longer stops
  polling, which failed them all as "unreachable". **Stuck jobs** on the admin **Status** page
  counts a job as stuck 5 minutes after its own time limit (25 minutes for a build, 50 for a
  move by default), instead of 30 minutes for every job.

### v0.1.0

The first public release. Platforms installed from earlier, unreleased commits may need a fresh
database.

