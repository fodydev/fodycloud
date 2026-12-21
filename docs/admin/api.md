# Admin API

Everything in the admin panel can also be automated through the API, for example to assign
plans from a payment system. This page lists the admin endpoints.

Admin endpoints live under `https://api.fodycloud.example/v1/admin/` and need an **admin API
token**.

## Create an admin API token

1. Select **Platform** in the admin panel's menu and find **Admin API tokens**.
2. Type a name that says where the token is used, for example `payments-sync`, and select
   **Create admin token**.
3. Copy the token. **It is shown only once.** Admin tokens start with `fca_`.

Revoke a token from the same card as soon as you no longer need it, or if it may have leaked.

Admin tokens and students' tokens never cross:

| Token | On `/v1/admin/…` | On the other endpoints and MCP |
|---|---|---|
| Admin token (`fca_…`) | allowed | `403 forbidden: admin tokens only work on /v1/admin` (MCP: `401`) |
| Student token (`fc_…`) | `403 forbidden: admins only` | allowed |

## Endpoints

| Method | Path | Body | Does |
|---|---|---|---|
| `GET` | `/v1/admin/users` | | Lists users with plan, apps and status. |
| `PUT` | `/v1/admin/users/{email}/plan` | `{"plan": "student", "valid_until": "2027-06-30T23:59:59Z", "note": "…"}` | Assigns a plan. |
| `GET` | `/v1/admin/grants` | | Lists the plan grants. |
| `POST` | `/v1/admin/grants` | `{"kind": "code", "plan": "student", "valid_until": "2027-06-30T23:59:59Z", "max_uses": 40, "note": "…"}` | Creates a plan grant (`"kind": "domain"` with `"domain"`); the answer's `code` is shown only once. See [Plan grants](plan-grants.md). |
| `DELETE` | `/v1/admin/grants/{id}` | | Disables a plan grant. |
| `POST` | `/v1/admin/users/{email}/ban` | `{"reason": "…"}` | Suspends a user. |
| `DELETE` | `/v1/admin/users/{email}/ban` | | Reinstates a user. |
| `GET` | `/v1/admin/banned-repos` | | Lists banned repositories. |
| `POST` | `/v1/admin/banned-repos` | `{"repo_url": "…", "reason": "…"}` | Bans a repository. |
| `GET` | `/v1/admin/abuse` | | Lists open abuse flags. |
| `GET` | `/v1/admin/metrics` | | The platform's metrics in Prometheus' text format (job queue, servers, email outbox, apps), for monitoring. |
| `GET` | `/v1/admin/nodes` | | Lists the servers: region, IP, status, apps, last contact, whether `reachable`. |
| `PUT` | `/v1/admin/regions/{name}` | `{"status": "closed"}` | Closes a region to new apps (`open` reopens it). |
| `PUT` | `/v1/admin/nodes/{name}` | `{"status": "draining"}` | Drains a server: no new apps (`active` undoes it). |
| `POST` | `/v1/admin/apps/{name}/move` | `{"node": "et-1"}` | Moves the app to an active server with its data; `202` with the deployment. See [Regions and servers](regions-and-servers.md#move-an-app). |
| `GET` | `/v1/admin/status` | | The diagnostics: the public snapshot, each server's last health report and `problems`, the email outbox and stuck jobs. See [Status and incidents](status-and-incidents.md). |
| `GET` | `/v1/admin/incidents` | | Lists the open incidents and maintenance, and those closed in the last 30 days. |
| `POST` | `/v1/admin/incidents` | `{"kind": "incident", "title": "…", "impact": "degraded", "regions": ["cm"], "body": "…"}` | Posts an incident (`impact`: `degraded` or `down`; no `regions` = the whole platform). A maintenance takes `"kind": "maintenance"`, `starts_at` and `ends_at` instead of `impact`. Returns its `id`. |
| `POST` | `/v1/admin/incidents/{id}/updates` | `{"status": "resolved", "body": "…"}` | Posts an update. Incidents: `investigating`, `identified`, `monitoring`, `resolved`; maintenance: `scheduled`, `in_progress`, `completed`. `resolved` and `completed` end it. |

Example:

```bash
curl -X PUT -H "Authorization: Bearer $FC_ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"plan":"student","valid_until":"2027-06-30T23:59:59Z","note":"paid by MoMo, ref 4F21"}' \
  https://api.fodycloud.example/v1/admin/users/student@univ.example/plan
```

Keep admin tokens for automation only, store them as secrets (for example a CI secret or a
password manager), and revoke them when the automation stops.

## Related

- [Admin overview](overview.md)
- [Authentication](../developer/authentication.md)
