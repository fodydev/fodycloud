# Monitoring and incidents

This page shows where to look when something goes wrong, then gives a fix for each common
incident. All commands run on the server, in `/opt/fodycloud`, as root.

## Where to look

| What | Command |
|---|---|
| Services and their health | `docker compose ps` |
| Control plane (web, API, builds, monitor) | `docker compose logs -f --since 30m control-plane` |
| Traefik (routing, certificates) | `docker compose logs --since 30m traefik` |
| Control-plane health (prints `ok`) | `docker compose exec control-plane wget -qO- http://127.0.0.1:8080/healthz` |
| Disk | `df -h / /var/lib/docker` |
| Firewall | `nft list table inet fodycloud` |
| Timers (backup, cleanup) | `systemctl list-timers 'fodycloud-*'` |
| The agent of another server (`nodes`), on that server | `docker compose logs -f --since 30m node-agent` |
| An app's containers | `docker ps -a --filter label=fodycloud.app=<app>` |

### Reading the control plane's log

The control plane and the agents write one line per event, with `server` (the server's name)
and `component` (`main`, `service`, `web`, `api`, `mcp`, `http`, `worker`, `monitor`, `auth`,
`hub`, `agent`, `deployer`, `mail`, `dns`, `zone`, `tls`, `health`, `certretry`, and `acme` for the
CA client's own steps: registration, challenges, issuance). `log_level`
(`debug`, `info`, `warn` or `error`; default `info`) and `log_format` (`text`, or `json` for a
log collector) set them. The admin CLI logs only warnings and errors, so a command prints its
result alone; `FC_CLI_LOG_LEVEL=info` shows more.

- **Where they are:** each server keeps its own platform logs in its journal, for
  `log_retention_days` (14 by default) within `log_max_size` (1G), so they survive restarts,
  upgrades and recreated containers. `docker compose logs --since 2h control-plane` reads them
  (`node-agent` on the other servers), and so does `journalctl CONTAINER_NAME=fodycloud-control-plane-1 --since "2 hours ago"`
  after a container was removed. In a cluster, read each server's own: a request ID followed to
  an agent is in that server's journal. What each `tofu apply` did on a server is in
  `/var/log/fodycloud/bootstrap.log` (8 weeks).
- **Traefik** logs only requests that failed (4xx, 5xx), were retried or took over 10 seconds,
  as JSON lines without headers or query parameters: `docker compose logs traefik | grep RequestPath`.
  The control plane's own lines cover every request to the platform's sites; Traefik's add the
  students' apps and what failed before the control plane.
- **Requests:** every request gets one `msg=request` line when it ends: method, host, path
  (never the query string, which can hold a token), status, duration, and the `user_id` or
  `admin_id` that made it. At the default level you see every change (`POST`, `PUT`, `PATCH`,
  `DELETE`), every refusal (401, 403, 404 and 422 at `info`; a malformed request or a rate
  limit, the other 4xx, at `warn`) and every error (5xx at `error`); pages and polls that only
  read, and a `GET`'s 401 or 404, are `debug`. The wake page's 503 ("Waking up", "is offline",
  "is moving") is an answer, not an error: `info`.
- **Events:** `component=service` lines say what changed, with the same `request_id` as the
  request that made it: `app created`, `app deleted`, `deployment queued` (with its
  `deployment` number), `plan changed`, `user suspended`, `account deleted`, `storage added`…
  The worker's `deployment started` and `deployment finished` (`outcome=ok`, `failed` with
  `err`, or `cancelled`) carry the same `deployment`, so `grep 'deployment=42 '` follows a
  deploy from the click to its result.
- **Request IDs:** each answer carries an `X-Request-Id` header, and the same `request_id`
  is on every line about that request, including the lines of the agent that forwarded a wake
  request. When a student reports an error, ask for the time and the page, then
  `docker compose logs --since 1h control-plane | grep 'request_id=<id>'`.
- **Ends of credentials:** `session ended` (sign-out), `sessions ended` (password changed,
  other sessions only), `sessions and tokens revoked` (password reset or suspension), and
  `account deleted…`, with the user's ID.
- **Other servers:** `operation on a server failed` names the server, the operation and
  why (not taken by the agent, or the agent stopped answering).
- **Slow queries:** the platform's PostgreSQL logs every statement slower than 500 ms
  (`docker compose logs postgres`).

Refusals say why, in a `reason` field:

| Line | Reasons |
|---|---|
| `session refused` | `unknown session` (signed out, password changed, suspended, or never issued), `session expired at …`, `user suspended` |
| `token refused` | `unknown token`, `token revoked`, `user suspended`, `not a student token`, `admin tokens only work on /v1/admin`, `admins only` |
| `request refused` | a 403 for a valid account: a read-only token, an unconfirmed email, `too many builds` |
| `sign-in refused` | `wrong email or password`, `account locked`, `suspended` |
| `rate limited` | `limit=login`, `signup`, `wake` or `token` |
| `cross-origin request refused` | a form posted from another site |
| `forge sign-in refused` | the state cookie was missing, or the forge refused |

Tokens never appear in the log: `session=` and `token=` are the first 8 characters of their
SHA-256, so one session can be followed without revealing it.

Admins receive emails for failed backups, failed backup checks, CPU-abuse flags and the
platform alerts below. Use `fodycloud admin notify` to send your own alerts
([Admin CLI](admin-cli.md#repositories-and-alerts)).

## Platform metrics

The control plane serves its own metrics in Prometheus' text format at
`https://api.<domain>/v1/admin/metrics`, for an admin API token (`fca_…`, created in the admin
panel under **Admin API tokens**). Each scrape reads them fresh from the database; scrape at most every
15 seconds (the API allows 120 requests a minute per token).

```yaml
scrape_configs:
  - job_name: fodycloud
    scheme: https
    metrics_path: /v1/admin/metrics
    authorization: { credentials_file: /etc/prometheus/fodycloud-token }
    static_configs: [{ targets: ["api.fodycloud.example"] }]
```

| Metric | Watch for |
|---|---|
| `fodycloud_jobs{kind,status}` | Jobs queued or running: a queue that only grows. |
| `fodycloud_job_oldest_queued_seconds` | Over a few minutes: workers stuck or a server down. |
| `fodycloud_jobs_finished_last_hour{kind,status}`, `fodycloud_job_duration_last_hour_seconds` | A rise of `failed`, or builds getting slower. |
| `fodycloud_node_heartbeat_age_seconds{node}`, `fodycloud_node_poll_age_seconds{node}` | Over 2 minutes: that server's agent can't reach the control plane. |
| `fodycloud_node_info`, `fodycloud_node_apps` | Servers, their status and their apps. |
| `fodycloud_outbox_pending`, `fodycloud_outbox_failing`, `fodycloud_outbox_oldest_seconds` | Emails not leaving: see [Emails don't arrive](#emails-dont-arrive). |
| `fodycloud_certificates{state="rate_limited"}`, `{state="pending"}` growing; `fodycloud_wildcard_certificate_expiry_seconds` under 20 days | The certificate queue is stuck: see [Addresses, DNS and certificates](addresses-and-tls.md#troubleshooting). |
| `fodycloud_apps{status}`, `fodycloud_users` | Growth. |
| `fodycloud_log_errors_total{component}` | A counter of the control plane's error lines since it started: alert on its rate (`rate(...[15m]) > 0` for `worker`, `mail` or `certs`), then read that component's lines (see [Reading the control plane's log](#reading-the-control-planes-log)). |

The apps' own CPU, memory and requests are on each app's page, not here.

## Platform alerts

Every 15 minutes, `fodycloud-health.timer` runs `/opt/fodycloud/health.sh`, which emails every
admin when:

| Alert | Threshold (setting, default) |
|---|---|
| A disk (`/` or `/var/lib/docker`) is almost full | `alert_disk_percent`, 85 % |
| Memory is almost all in use | `alert_memory_percent`, 90 % |
| A TLS certificate expires soon (apps, custom domains and the platform's own) | `alert_cert_days`, 14 days |

An alert is sent again at most once a day while the problem lasts, and a "Resolved" email
follows when it is gone. Run the check by hand with `systemctl start fodycloud-health.service`
and read its result with `journalctl -u fodycloud-health -n 20`.

Per-app CPU, memory and requests are on each app's page (for its owner) and through the API.

## The platform is down

1. `docker compose ps`: every service should be `running (healthy)`.
2. If one isn't: `docker compose logs --since 1h <service>`, then `docker compose up -d`.
3. If the control plane keeps restarting, its log usually names the cause: the database is
   unreachable, a migration failed, or a configuration value is invalid.
4. If nothing answers on ports 80/443: `nft list table inet fodycloud` and
   `systemctl status fodycloud-firewall`. Never run `nft flush ruleset`: it also removes Docker's
   rules.

## Builds stay queued or fail for everyone

1. `docker compose logs --since 30m control-plane | grep -i build` shows the worker's errors.
2. Check BuildKit, which runs builds in its own container: `docker compose ps buildkitd` should
   say `healthy`, and `docker compose logs --since 30m buildkitd` shows its errors. Restart it
   with `docker compose restart buildkitd` (builds in progress fail).
3. Check the control plane's link to it:
   `docker compose exec control-plane docker buildx inspect fodycloud-builder --bootstrap`.
   If it's broken, remove it and restart the control plane, which creates it again at startup:
   `docker compose exec control-plane docker buildx rm fodycloud-builder`, then
   `docker compose restart control-plane` (on a node: `node-agent`).
4. Disk full is a common cause: see below.

## The disk is full

1. `df -h /var/lib/docker` and `docker system df`.
2. Run the weekly cleanup now: `systemctl start fodycloud-prune.service`. It trims the build
   cache to 20 GB and removes app images older than two weeks that no container uses.
3. Old database dumps live in `/var/backups/fodycloud` (kept `backup_retention_days`).
4. If it is still full, grow the data disk, or lower the plans' `disk` limits.

## A server stops reporting

With servers in other regions (`nodes`), the admin panel's **Regions and servers** card and
**Status** page show a server not heard from for 2 minutes as **unreachable**. No email is sent:
watch the **Status** page, or point an external uptime monitor at
`https://<node>.ping.apps.<domain>/` (an empty `204` from that server).

Its apps keep running and answering visitors as long as the server is up; only their builds and
operations wait. On that server, in `/opt/fodycloud`:

1. `docker compose ps`: `node-agent`, `traefik`, `apps-dns` and `apps-postgres` should be
   running.
2. `docker compose logs --since 30m node-agent`: the agent says why it can't reach
   `https://nodes.<domain>`, for example DNS, a certificate error, or `401` (the server was
   removed from `nodes`, or its token changed: run `tofu apply`).
3. From the server, `curl -sI https://nodes.<domain>/` must answer (`404` is fine).

If the server is gone for good, see [Rebuild a lost node](backups-and-restore.md#rebuild-a-lost-node).
To keep students from creating apps there meanwhile, close its region or drain it from the admin
panel.

## An app answers from the wrong server

With `nodes`, every server answers DNS for the apps with the address of each app's server:

```bash
dig +short <app>.apps.<domain> @<each server's address>
```

All must return the app's server. A server returning the main server's address for an app on a
node hasn't received the latest list: its agent can't reach the control plane (see above). No
answer at all: port 53 is blocked, or `docker compose ps apps-dns` isn't healthy there.

## Certificates fail

See [Addresses, DNS and certificates](addresses-and-tls.md#troubleshooting).

## Emails don't arrive

Email is queued in the database and sent in the background, with retries.

```bash
docker compose exec -T postgres psql -U fodycloud -d fodycloud -c \
  "SELECT to_addr, subject, attempts, last_error FROM email_outbox WHERE sent_at IS NULL ORDER BY id DESC LIMIT 10;"
```

`last_error` shows what the SMTP server answered. Check `smtp_*` in `terraform.tfvars`: the
platform requires STARTTLS when it sends credentials.

After an upgrade that changes the policies, the control plane emails every student about them,
50 a minute, so other email isn't held up. Their progress:

```bash
docker compose exec -T postgres psql -U fodycloud -d fodycloud -c \
  "SELECT policy_mailed_version, count(*) FROM users GROUP BY 1;"
```

Alerts from the other servers (failed backups, disk) come through the control plane, with the
server's name in the subject (`[cm-1] Backup failed…`), at most 20 an hour per server.

## A student's app misbehaves

| Situation | Action |
|---|---|
| Uses all its CPU | It appears in the admin panel's **Abuse flags**; see the [admin guide](../admin/abuse-and-bans.md). |
| Mining, attacks, phishing | Suspend the account and ban the repository from the admin panel. |
| Needs to stop right now | `docker stop <container>` (from `docker ps --filter label=fodycloud.app=<app>`), then suspend the account. |

## Restore data

See [Backups and restore](backups-and-restore.md).
