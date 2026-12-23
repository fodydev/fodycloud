# The control plane's Go packages

Everything under `internal/` is the control plane: one binary (`cmd/fodycloud`) that serves the
websites, the API and MCP, runs the build worker and the monitor, and provides the admin CLI.

## How a request flows

```
browser ─┐                       ┌─ web (dashboard, admin panel, home, docs, wake pages)
script ──┼─ Traefik ─ sites ─────┼─ api (REST /v1)            ──┐
agent ───┘   (by host name)      └─ mcpserver (MCP /mcp)        ├─ service ─ PostgreSQL
                                                                │   (every business rule)
worker ─ claims queued deployments ─ builder ─ deployer ────────┘
monitor ─ docker stats + Traefik metrics ─ abuse flags, idle sleep
```

- **`service` holds every business rule**: ownership, plans and quotas, validation, the stack
  review. `api`, `web` and `mcpserver` only translate HTTP/MCP to service calls and back. A new
  rule goes in `service` first.
- **The `deployments` table is the job queue.** The service inserts a `queued` row; the worker
  claims it (`FOR UPDATE SKIP LOCKED`), runs the builder and the deployer, and records the result.

## Packages

| Package | Role | Start reading at |
|---|---|---|
| `service` | Business rules, one file per topic: `apps.go`, `deployments.go`, `stack.go`, `env.go`, `domains.go`, `plans.go`, `moderation.go`, `accounts.go`, `oauth.go`, `jobs.go`, `sleep.go`, `logs.go`, `metrics.go`, `abandoned.go`, `storage.go`, `legal.go`, and for the servers `nodes.go` (regions, nodes, the apps' zone), `runtime.go`, `move.go`, `status.go`. | `service.go` (the `Service` type and errors) |
| `auth` | Accounts and credentials: students (`User`, sessions, `fc_` tokens) and admins (`Admin`, admin sessions, `fca_` tokens), in separate tables. | `auth.go`, `admin.go` |
| `sites` | The platform's addresses and their roles, from the base domain. | `sites.go` |
| `web` | The websites. `router.go` picks a site by host; `dashboard.go`, `admin.go`, `docs.go`, `wake.go` serve them; `sessions.go` handles cookies; `templates/` and `static/` are embedded. | `router.go` |
| `api` | REST API under `/v1`: students' endpoints and admin endpoints, JSON errors. | `api.go` (`Handler`) |
| `mcpserver` | MCP tools for AI assistants, over the same service calls. | `mcpserver.go` |
| `worker` | Claims a server's jobs from the queue and runs them: analyses, builds and deploys, moves (`move.go`). | `worker.go` |
| `stacks` | The catalog of languages and frameworks, validation, Railpack options, detection mapping. | `stacks.go` (`Catalog`) |
| `builder` | Clone, analyse (Railpack), build (BuildKit). | `builder.go` (`Detect`, `Build`) |
| `deployer` | Runs app containers with plan limits and Traefik labels; blue/green swap. | `deployer.go` |
| `monitor` | Per-app metrics, CPU-abuse detection, idle sleep and the unused-app rule, on every server's samples. | `monitor.go` |
| `mail` | Email templates, the outbox and SMTP delivery. | `mail.go` |
| `plans` | Loads plan limits from `plans.json` (written by OpenTofu). | `plans.go` |
| `ratelimit` | Token buckets, login lockout, client IP. | `ratelimit.go` |
| `repo` | Repository URL validation and safe `git` invocation. | `repo.go` |
| `dockercli` | Thin wrapper over the `docker` CLI (needed for buildx anyway). | `docker.go` |
| `config` | Environment variables (`FC_*`) → `Config`. | `config.go` |
| `db` | Connection and embedded migrations (`migrations/0001_init.sql`). | `db.go` |
| `oauth` | Sign-in with a forge (GitHub, GitLab, Codeberg): authorization code with PKCE, verified emails. | `oauth.go` |
| `sse` | Server-sent events, for live build logs. | `sse.go` |
| `node` | A server's operations (`Runtime`): `Local` on this server, or a remote node through its agent. | `node.go` |
| `nodeapi` | The control plane's hub for the nodes' agents (`hub.go`) and the agent (`agent.go`): long polls, results, data transfers, the zone and status copies. | `hub.go`, `agent.go` |
| `appsdb` | The apps' PostgreSQL server of a server: databases, roles, sizes, dumps. | `appsdb.go` |
| `appsdns` | The authoritative DNS server of `apps.<domain>`, from a zone file; latency probes. | `appsdns.go` |
| `sample` | A server's app containers' CPU, memory and request counters, for the monitor. | `sample.go` |
| `health` | A server's health report (disk, memory, load, checks, the host scripts' records). | `health.go` |
| `statuspage` | The public status page: snapshot types and rendering. | `statuspage.go` |
| `certretry` | Asks Traefik again for certificates it failed to get. | `certretry.go` |
| `periodic` | Background loops: `Every`, `Logged` (a failure logged once, then the recovery), `Retry`. | `periodic.go` |
| `fsutil` | `WriteFileAtomic`, for files another process reads. | `fsutil.go` |

The user, developer and admin guides are embedded from the top-level `docs/` package.

## How the multi-server parts work

The rules these rely on are in `AGENTS.md`; this is how they fit together.

### Moving apps

A deployment of kind `move` (`node` = new server, `from_node` = old) run by the new server's worker. It builds the running commit there (`builder.Spec.Commit`) while the old one serves, sets the move `deploying` (from then `AppsZone` answers the new server's IP), creates the empty volume and database, `Stop`s the app on the old server (only with a volume or database), streams `ExportVolume`→`ImportVolume` and `DumpDB`→`RestoreDB` (busybox tar in the probe image; `pg_dump -Fc`/`pg_restore --role` through `docker exec` in apps-postgres), waits until every agent's copy of the zone holds the switch (`StaleZoneCopies`, from the serial each agent sends in `If-None-Match`: `nodeapi.Hub.ZoneCopies`; refused before the stop when a copy is over 2 min old, failed after 5 min) and, only without the control plane's wildcard (`WildcardCerts`), `DefaultDNSSettle` (90 s) after the DNS switch so the new server's own certificate request succeeds (Traefik asks once and doesn't retry); with it the certificate is already on the new server (`ServerTLS` includes apps moving there), deploys, then `CompleteMove` switches `apps.node` and the app's queued jobs in one transaction, under the app's row lock (`lockApp`, also taken by `enqueueMove` and `removeApp`). One active move per app (`deployments_one_move_idx`). A stopped app, or a suspended account's, moves without starting (`MoveShouldStart`); `CompleteMove` returns whether it runs, so one stopped meanwhile is stopped on the new server. Stop, start, restart and rollback return `errMoving` during a move. Failure before the switch starts the app again on the old server, then empties the new one (`recoverMoves` does it after a control-plane restart); the old server is emptied after the switch. A copy left behind (server unreachable) is retried every 2 min by the new server's worker (`deployments.cleaned_at`); every cleanup goes through `EmptyMoveCopy`, which never empties the server the app runs on now. Admins skip the hourly limit. Between nodes the data goes through the control plane in 2 MiB chunks (`nodeapi/transfer.go`: `PUT|GET /v1/transfers/{id}/{seq}`, each request under Traefik's 60 s), relayed in memory. Students: open regions, once an hour (`MoveApp`); admins: any active server (`AdminMoveApp`, never MCP). Rollbacks only use images built on the app's current server. `WakeApp` answers "moving" so the old server's wake page never restarts it mid-copy.

### Backups per server

Local dumps, then, with `backup_s3_*`, restic to the server's **own** repository and password (`config/backup.env`): the main server at `<bucket>` (`restic_password`), each node at `<bucket>/nodes/<node>` or its `node_backup_s3` storage (`random_password.node_restic`, output `node_restic_passwords`), so a node can't decrypt the platform database's backup. `RESTIC_HOSTNAME` (host.env) is `fodycloud` on the main server (keeps its snapshots' grouping) and the node's name elsewhere. Host scripts alert through `admin notify` on the main server and `fodycloud node notify` in the agent's container on nodes (`POST nodes.<domain>/v1/notify`, `[node]` subject prefix, 20/hour per node). `backup-offsite-ok` in `/var/lib/fodycloud-host` marks a run that reached the off-site copy (`health.Report.Offsite`, admin Status page). Test fixtures publish SeaweedFS on the main server's IP for the nodes, and its firewall accepts that port from the nodes only (`test_s3_from`; the forward chain drops every other published port but 80/443).

### Status page

Every 30 s `service.ComputeStatus` builds a `statuspage.Snapshot` (per region: hosting, builds, databases, backups; platform: dashboard & API, email; admins' incidents) from heartbeats and health reports, counts it in `status_daily` (90 days) and keeps it in memory; `status.<domain>`, `/status.json` and `GET /v1/status` serve it with no query per visitor. Rules are the pure `computeStatus`. Agents keep a copy (`GET nodes.<domain>/v1/status`) and serve it at `<node>.status.apps.<domain>` (zone records `<node>.status`, Traefik `status-copy` router) with a stale banner when the control plane is down. Students with apps in an incident's regions see a dashboard banner (`ActiveNotices`); no email.

### Certificates

The control plane gets the apps' certificates through **one queue**, the `certificates` table (`RunCerts`, `CertsOnce`, due at `next_attempt_at`, renewed at 2/3 of their life): the wildcard `*.apps.<domain>` (+ `*.ping.`, `*.status.`) through DNS-01 when `AppsDNS` (TXT records `appsdns.TXTPrefix` added to `AppsZone`; lego's propagation check is replaced by `challengePublished`: own zone file written and every live agent's copy current), and each verified custom domain through HTTP-01 (`/.well-known/acme-challenge/` on every server's `web` entry point → `wake.yml`'s `acme-challenge` router → the control plane or the agent, which forwards it like a wake request → `Web.serveChallenge`). It counts its own orders (`acme_orders`, `acme_limits`), waits out the CA's `Retry-After`, re-checks a custom domain's DNS before ordering (failed validations count too), and backs off failures (5 min doubling, max 1 day). Keys are sealed with `secretbox` (`cert:<name>`, `acme-account`; `ResealSecrets` covers them). `ServerTLS(node)` renders each server's `traefik/dynamic/fodycloud-apps-tls.yml` (JSON read as YAML, mode 600; the control plane writes its own, agents fetch `GET /v1/tls` every 15 s): routers for the custom domains of the apps on that server or moving there (the app's `app-<name>@docker` service, or the wake service while it sleeps), an HTTP router (priority 100, above the entry point's redirect at 10) while the certificate is pending, and the certificates. Students see `https` `pending`/`active` (`DomainStatus`, `custom_domain_states`) and get the `https-ready` email. Traefik's own resolver (`tls`, **TLS-ALPN-01**, because Traefik's HTTP-01 router would take every challenge path) keeps only the platform's sites, and the apps' names without `apps_dns`. Admins get "The apps' certificate expires soon" at 14 days; metrics `fodycloud_certificates`, `fodycloud_wildcard_certificate_expiry_seconds`.

## Conventions

See [CONTRIBUTING.md](../CONTRIBUTING.md#go) for the Go conventions, and `AGENTS.md` for the
project's rules (two kinds of accounts, MCP annotations, email, migrations…).
