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

## Conventions

See [CONTRIBUTING.md](../CONTRIBUTING.md#go) for the Go conventions, and `CLAUDE.md` for the
project's rules (two kinds of accounts, MCP annotations, email, migrations…).
