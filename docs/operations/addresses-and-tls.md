# Addresses, DNS and certificates

Each address of a platform has one role. This page lists them, the DNS records they need, and
how their HTTPS certificates are obtained.

## Addresses and DNS records

| Address | Role | DNS record |
|---|---|---|
| `<domain>` | Home page, and the user and developer guides at `/docs`. Signed-in visitors are sent to the dashboard. | `A <domain>` |
| `dashboard.<domain>` | Students' sign-in, sign-up and dashboard; the guides at `/docs` for signed-in students. | `A dashboard.<domain>` |
| `admin.<domain>` | Admin panel and admin guide (`/docs`), for admin accounts only. | `A admin.<domain>` |
| `api.<domain>` | REST API under `/v1`. | `A api.<domain>` |
| `mcp.<domain>` | MCP server at `/mcp`. | `A mcp.<domain>` |
| `status.<domain>` | Public status page, with `status_page = true` (see [below](#status-page)). | `A status.<domain>` |
| `<app>.apps.<domain>` | Student apps. | `A *.apps.<domain>` |

`tofu output dns_records` prints them with the server's address. A wildcard `A *.<domain>` plus
`A <domain>` also works.

Students' custom domains point to their app with a `CNAME` to `<app>.apps.<domain>` (or an `A`
record to the app's server for an apex domain); they configure that themselves.

### Apps on several servers

With `nodes`, each app runs on one server, and its name must lead visitors there. Every server
then runs a small DNS server that answers for `apps.<domain>` (`apps_dns`, on by itself with
`nodes`): `<app>.apps.<domain>` gets the address of the app's server, and names with no app get
this server's address (its "No app here" page). You delegate `apps.<domain>` to these servers
instead of creating the `*.apps.<domain>` wildcard:

| Record | Value |
|---|---|
| `NS apps.<domain>` | `ns-<node>.<domain>`, one record per server (this one included) |
| `A ns-<node>.<domain>` | that server's address |

`tofu output dns_records` lists them. To check, `dig +short NS apps.<domain>` lists every
server, and `dig +short <app>.apps.<domain>` returns the address of the app's server.

- Each server answers on port 53 (UDP and TCP), only for `apps.<domain>`: it isn't an open
  resolver. Allow port 53 in your provider's firewall, if it has one.
- Answers live 60 seconds. A new app's name is in every server's answers within about 25
  seconds of its creation.
- Every server gives the same answers and keeps its last copy, so names keep resolving while
  one server is down, including this one.
- `apps_dns` doesn't work with DNS-01 (`acme_dns_provider`): the delegated zone is no longer at
  your DNS provider. App names then get one HTTP-01 certificate each, from their own server.
- Each server also answers `<node>.ping.apps.<domain>` with an empty `204`, under its own
  certificate. The dashboard times these to preselect the region closest to a student; nothing
  is recorded. They need no record of yours.
- On a single server, `apps_dns` is off: the wildcard record is all you need. Setting
  `apps_dns = true` there is possible (with the same records as above, for one server).

### Status page

With `status_page = true`, the control plane serves a public status page at `status.<domain>`
(and its data at `/status.json`): per region, whether app hosting, builds, databases and
backups work, computed every 30 seconds, plus the incidents and maintenance admins post. It
needs the `A status.<domain>` record; its certificate is obtained like the others.

With `apps_dns`, every other server also serves a copy of the last status at
`<node>.status.apps.<domain>`, under its own certificate and with no record of yours. When the
control plane's server is down, these copies stay readable, with a banner saying how old they
are; the page lists their addresses at the bottom. To be warned yourself when the control
plane's server is down, point an external uptime monitor at `https://status.<domain>/status.json`.

The admin panel's **Status** page doesn't depend on `status_page`: it is always there.

## Certificates

Traefik obtains certificates with ACME. Three modes, set in `terraform.tfvars`:

| Mode | Settings | Certificates |
|---|---|---|
| Let's Encrypt, HTTP-01 (default) | `acme_email` | One per hostname, issued on the first visit after the router appears. |
| Let's Encrypt, DNS-01 | `acme_email`, `acme_dns_provider`, `acme_dns_env` | A wildcard for `*.apps.<domain>`: new apps get HTTPS without waiting. `acme_dns_provider` is a [lego provider code](https://doc.traefik.io/traefik/https/acme/#providers), such as `cloudflare`. |
| Private ACME CA | `acme_ca_server`, `acme_ca_root_pem` | From your own CA (step-ca, smallstep, …). |
| None | `acme_email = ""` | Self-signed: browsers warn. Only for tests. |

`tofu output tls_mode` shows the active mode. Students' custom domains always use HTTP-01.

**Let's Encrypt rate limits** apply per registered domain: 50 new certificates per week. With
HTTP-01, every student app is one certificate under your domain, so a busy platform should use
DNS-01 (one wildcard). With `nodes`, the apps' DNS rules DNS-01 out, so each app gets its own
certificate. Each move adds one more for the server the app lands on, and
the same name gets at most 5 certificates a week, so an app moved back and forth more often than
that keeps Traefik's default certificate until the week ends. Plan for this limit when you have
many apps or moves.

## Troubleshooting

| Symptom | Check |
|---|---|
| The browser warns about the certificate | `docker compose logs traefik \| grep -i acme` on the server. Common causes: DNS doesn't point to the server yet, port 80 is blocked upstream, or `acme_staging` is still `true`. |
| `NXDOMAIN` or the wrong server | `dig +short dashboard.<domain>` must return the server's address. |
| An app on a node resolves to the wrong server, or not at all | With `nodes`: `dig +short <app>.apps.<domain> @<server address>` against each server. No answer: port 53 is blocked, or `docker compose ps apps-dns` on that server isn't healthy. The control plane's address for an app on a node: the node's agent can't reach the control plane (`docker compose logs node-agent`). |
| A new app has no certificate for a minute | Normal with HTTP-01: the certificate is requested when the app starts on its server. |
| An app, a site or a server's probe keeps Traefik's default certificate | Traefik requests a certificate once, when the name appears; a failed request (the server was restarting, DNS pointed elsewhere, port 80 unreachable) isn't retried by Traefik itself. FodyCloud asks it again after `cert_retry_after` (default `15m`), at most once per that period, while the name still lacks it: look for `certificates missing` in `docker compose logs control-plane` (main server) or `node-agent` (other servers). Students' custom domains are retried along with them, never on their own. |
| A name with no app shows a certificate warning | Normal: no app, no certificate. The "No app here" page is served with Traefik's default certificate. |
