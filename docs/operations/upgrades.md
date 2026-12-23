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
changes that student's plan; apps aren't restarted for you. A plan's `memory_total` (what all of
a student's apps share; empty = `memory` × `max_apps`) applies to the next app started or
created: running apps aren't stopped when it shrinks, until that student's plan changes.

## Database migrations

The control plane applies the SQL files of `internal/db/migrations/` in order at startup, each
once, in a transaction: a failed migration changes nothing and the control plane doesn't start.

Before `v1.0.0`, FodyCloud is experimental: a minor version (`v0.2.0`) may reset the schema
instead of migrating it, and then needs a **fresh database**. Its [upgrade notes](#upgrade-notes)
say so. From `v1.0.0` on, upgrades will migrate your database **in place**: migrations will only
move forward, keep your data, and leave the schema usable by the previous version's control
plane, so you can go back to it without restoring the database.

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

### v0.2.0 (unreleased)

**Fresh install only.** The schema was reset into a single `0001_init.sql`, and settings changed
without compatibility shims. A platform installed from `v0.1.0` or an earlier commit can't be
upgraded in place. Back up what you need, then install again with an empty database (see
[Install](install.md)). Going back to `v0.1.0` needs a fresh database too.

What's new, with the guides that describe it:

- apps on several servers, in regions students choose (`nodes`, `apps_dns`): see
  [Apps on several servers](addresses-and-tls.md#apps-on-several-servers);
- moving apps between regions, one move at a time per app;
- an optional public status page (`status_page`) and a **Status** page in the admin panel;
- sign-in with GitHub, GitLab or Codeberg (`oauth_*`): see
  [Sign-in with GitHub, GitLab or Codeberg](forge-sign-in.md);
- off-site backups per server (`node_backup_s3`, output `node_restic_passwords`);
- certificates Traefik failed to get are requested again (`cert_retry_after`);
- the build time limit is a setting, `build_timeout` (15m, as before);
- policies announced to students for you when their version changes;
- the control plane gets the apps' certificates through one queue under the CA's limits: a
  wildcard for the apps' names with `apps_dns`, and students' custom domains, served over HTTP
  while pending, with no app restart when a domain is added (`acme_limits`): see
  [Certificates](addresses-and-tls.md#certificates). Traefik's own resolver now uses
  TLS-ALPN-01, so port 443 must be reachable from the internet for the platform's sites;
- app sizes: a plan's `memory` and `cpus` are the most one app may have, and its
  `memory_total` is shared by all of a student's apps (see
  [Change the configuration](#change-the-configuration));
- plan grants: a plan for every student of a school email domain, or for whoever redeems a
  partner code (see the [admin guide](../admin/plan-grants.md));
- unused apps: after the plan's `abandon_after_days` without use, the student is warned, and
  the app is stopped `abandon_grace_days` (7) later unless it's used again; apps are never
  deleted;
- each app's bandwidth counted per calendar month against the plan's `bandwidth_monthly`
  (checked every `bandwidth_check_interval`): the student is emailed at 80% and 100%, and the
  app is flagged in **Abuse flags** at 100%, never stopped;
- platform logs in journald on every server, kept `log_retention_days` (14) within
  `log_max_size` (1G), one line per request with its request ID and the server's name (see
  [Reading the control plane's log](incidents.md#reading-the-control-planes-log));
- platform metrics for Prometheus at `/v1/admin/metrics` (see
  [Platform metrics](incidents.md#platform-metrics));
- for students: the last output of an app's previous version is kept after a redeploy, on
  the **Logs** tab.

Settings you must now set yourself: if you override `images`, list every image, `probe`
included.

**The default plans changed.** If you don't set `plans`, the defaults are now:

- **free:** an app up to 512 MB and 0.5 vCPU (Java fits), 512 MB for all apps, 10 GB of
  bandwidth per app and month;
- **student:** 2 GB for all apps, 2 custom domains per app, sleep after 3 hours, stopped when
  unused for 90 days, 50 GB of bandwidth;
- **research:** 8 GB for all apps, 5 custom domains per app, stopped when unused for 90 days,
  200 GB of bandwidth.

To keep other limits, set `plans` in your `terraform.tfvars` (see `variables.tf`).

New secret to keep: `secrets_key` (`tofu output -raw secrets_key`) encrypts the students'
environment variables and database passwords in the platform's database. Store it with
`restic_password`: a database restored without it is unreadable.

### v0.1.0

The first public release. Platforms installed from earlier, unreleased commits may need a fresh
database.

