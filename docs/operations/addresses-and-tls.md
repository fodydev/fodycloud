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
- `apps_dns` doesn't work with `acme_dns_provider`: the delegated zone is no longer at your DNS
  provider. It doesn't need it: the control plane gets the apps' wildcard certificate through
  these servers (see [Certificates](#certificates)).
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

Certificates come from an ACME CA, Let's Encrypt by default, set in `terraform.tfvars`:

| Settings | CA |
|---|---|
| `acme_email` | Let's Encrypt (`acme_staging = true` for its staging CA while you set up). |
| `acme_ca_server`, `acme_ca_root_pem` | Your own ACME CA (step-ca, smallstep, …). |
| `acme_email = ""` | None: self-signed, browsers warn. Only for tests. |

Who requests which certificate (`tofu output tls_mode`):

| Names | Requested by | How |
|---|---|---|
| The platform's sites (`<domain>`, `dashboard.`, `admin.`, `api.`, `mcp.`, `status.`, `nodes.`) | Traefik, on the main server | One per name, TLS-ALPN-01 (port 443). |
| Apps, with `apps_dns` (always with `nodes`) | The control plane | **One wildcard** for `*.apps.<domain>` and the servers' probe and status names, through DNS-01 answered by the servers' apps DNS; sent to every server. New apps and moved apps have HTTPS at once. |
| Apps, without `apps_dns` | Traefik, on the app's server | With `acme_dns_provider`: a wildcard through your DNS provider ([lego provider code](https://doc.traefik.io/traefik/https/acme/#providers), such as `cloudflare`, with `acme_dns_env`). Otherwise one per app, TLS-ALPN-01. |
| Students' custom domains | The control plane | One per domain, HTTP-01, once its DNS is verified; sent to the app's server. |

The control plane's certificates go through **one queue**, so the platform stays under the CA's
rate limits. A custom domain waiting in it is served over plain HTTP, and the student sees
**HTTPS pending** with the reason and the next attempt, then gets an email once it's issued.
The queue:

- counts its own orders: at most `acme_limits.orders_per_3h` (default 250, for Let's Encrypt's
  300 new orders per account per 3 hours) and `acme_limits.certificates_per_domain_week` per
  registered domain (default 45, for Let's Encrypt's 50 per week); raise them if Let's Encrypt
  grants you more;
- waits as long as the CA asks when it refuses an order for its limits all the same;
- checks that a custom domain still points to the platform before each order, because failed
  validations count against limits too (5 per name per hour); failures are retried after 5
  minutes, then twice as long each time, up to a day;
- renews each certificate at two thirds of its life (60 days for Let's Encrypt).

The certificates' private keys are sealed in the database with `secrets_key`, like students'
secrets, and written in clear only to each server's Traefik file
(`traefik/dynamic/fodycloud-apps-tls.yml`, mode 600). Every server holds the apps' wildcard key:
a server that serves apps can impersonate any app, as its apps DNS already could.

**On a platform with many custom domains,** two steps help with Let's Encrypt's limits:

1. Add `apps.<domain>` to the [Public Suffix List](https://publicsuffix.org/submit/): each app's
   name then counts as its own registered domain, and browsers isolate the apps' cookies from
   each other.
2. Ask Let's Encrypt for a [rate limit adjustment](https://isrg.formstack.com/forms/rate_limit_adjustment_request)
   as a hosting provider, then raise `acme_limits` to match.

## Troubleshooting

| Symptom | Check |
|---|---|
| The browser warns about the certificate | `docker compose logs traefik \| grep -i acme` on the server. Common causes: DNS doesn't point to the server yet, port 80 is blocked upstream, or `acme_staging` is still `true`. |
| `NXDOMAIN` or the wrong server | `dig +short dashboard.<domain>` must return the server's address. |
| An app on a node resolves to the wrong server, or not at all | With `nodes`: `dig +short <app>.apps.<domain> @<server address>` against each server. No answer: port 53 is blocked, or `docker compose ps apps-dns` on that server isn't healthy. The control plane's address for an app on a node: the node's agent can't reach the control plane (`docker compose logs node-agent`). |
| A new app has no certificate for a minute | Normal without `apps_dns`: Traefik requests it when the app starts on its server. |
| Apps have no valid certificate, with `apps_dns` | `docker compose logs control-plane \| grep -i certificate` on the main server. `certificate not issued` gives the CA's error; the queue retries on its own. Check that every server answers `dig +short TXT _acme-challenge.apps.<domain> @<server>` during an attempt, and port 53 is open. The admins get an email "The apps' certificate expires soon" 14 days before it expires unrenewed. |
| A custom domain stays **HTTPS pending** | Its reason is on the app's page (**Check status**) and in `certificate not issued` log lines. The CA's rate limit: wait, or ask Let's Encrypt for more. Its DNS no longer points here: the student fixes it. |
| A site or, without `apps_dns`, an app keeps Traefik's default certificate | Traefik requests a certificate once, when the name appears; a failed request (the server was restarting, DNS pointed elsewhere, port 443 unreachable) isn't retried by Traefik itself. FodyCloud asks it again after `cert_retry_after` (default `15m`), at most once per that period, while the name still lacks it: look for `certificates missing` in `docker compose logs control-plane` (main server) or `node-agent` (other servers). |
| A name with no app shows a certificate warning | Normal: no app, no certificate. The "No app here" page is served with Traefik's default certificate. |
