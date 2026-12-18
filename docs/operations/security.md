# Security model

This page summarises what protects the platform, its students and their apps, and what you,
the operator, must protect yourself.

## Trust boundaries

| Component | Trust | Why |
|---|---|---|
| Control plane | trusted | It mounts the host's Docker socket (root-equivalent) to build and run apps. Only FodyCloud's own code runs there: it never reads a student's repository itself. |
| Repository analysis | untrusted | `git clone` and `railpack prepare` (with mise) read the student's repository in a throwaway container (`fodycloud.sandbox` label): the control plane's image, as `nobody`, with no capabilities, no Docker socket and no platform secret, 512 processes and the builder's memory and CPU limits, on the `fodycloud-build` network. It sees only that job's folder. |
| Builds | untrusted | Student code runs only inside BuildKit (`buildkitd`), on the `fodycloud-build` network. BuildKit is rootless: not privileged, as an unprivileged user in its own user namespace, with Docker's default capabilities, so escaping a build step doesn't give root on the host. It needs Docker's seccomp and AppArmor profiles and `no-new-privileges` lifted to create that namespace (`newuidmap` gains its capabilities from its file). Each app's build cache is separate. |
| Apps | untrusted | Student code runs as unprivileged containers (`cap-drop ALL` except `NET_BIND_SERVICE`, which PHP's FrankenPHP binary requires; `no-new-privileges`) on `fodycloud-apps`. An app's Valkey cache runs on a network private to that app, with no internet access. With `app_runtime = "runsc"` (per server), apps run on [gVisor](https://gvisor.dev): each gets a kernel of its own in user space, so a kernel bug an app triggers doesn't reach the host, at the cost of slower system calls and file access. |
| Students' databases | trusted service, untrusted clients | `apps-postgres` sits on `fodycloud-apps` at the `.3` address; the firewall lets apps reach only its port 5432. `pg_hba` lets each app's role open only its own database (`sameuser`), and the superuser `fcadmin` only from the control plane's internal `appsdb` network. Each app's role has a connection limit from its plan, a cap on temporary files it can't lift (`apps_db_temp_file_limit`, so one app can't fill the disk with a runaway query), and open transactions ended after 10 idle minutes. |
| Traefik | trusted | Reaches Docker only through a read-only socket proxy. |

## Protections

| Protection | How |
|---|---|
| Network isolation | Apps and builds can't reach each other, the host, the database, or private and cloud-metadata networks. Traefik is their only way in. |
| Egress | Apps and builds can't send email on port 25 or reach common mining-pool ports. |
| Resource limits | CPU, memory, processes and disk per app, from the plan. Builds: 2 CPUs, 4 GB, 15 minutes. |
| Accounts | Passwords hashed with bcrypt. Sessions and API tokens stored as SHA-256 hashes. Admin accounts are separate from student accounts, with 8-hour sessions. |
| Cookies | Host-only (`__Host-` prefix), so student apps under `*.apps.<domain>` can't read or plant them. Same-origin check on every form. |
| Rate limits | Sign-in: 10/min per IP, and a 15-minute lockout after 5 failures on an account. Sign-up and password reset: 5/hour per IP. API and MCP: 120/min per account. Builds: 20/hour per student. |
| Email verification | Students confirm their address before deploying (when SMTP is configured). |
| Abuse | Apps at their CPU limit for 30 minutes are flagged; on the free plan, two flags in 24 h stop the app. Admins can suspend accounts and ban repositories, under the acceptable-use policy that students accept at sign-up. |
| Server | Key-only SSH, fail2ban, nftables firewall (only SSH, 80 and 443 in, plus 53 with the apps' DNS), unattended security upgrades. |
| Repositories | Cloned over HTTPS without credentials, no hooks, no submodules, in the analysis sandbox. The platform's settings file is written into the clone without following a link the repository put at its name. |

## Servers in other regions

With `nodes`, each other server runs only Traefik, a PostgreSQL server for its own apps, its
apps' DNS server and the node agent. It holds:

- its agent's token (`fcn_…`, stored as a hash on the control plane), which lets it take only
  its own builds and operations, report its health, read the apps' DNS list and the status, and
  send alerts (20 an hour);
- its own apps: their code, environment variables, files and databases;
- its own backup password, which decrypts only its own backups.

Apps on the main server share a kernel with the control plane, which holds the Docker socket and
every secret. With other servers, `apps_on_control_plane = false` keeps them off it (see
[Add a server in another region](regions-and-servers.md#keep-apps-off-the-main-server)).

It holds no platform password, no admin or student account, and no access to the platform's
database. Someone who takes over such a server can read and change its own apps' data, but not
the other servers' or the platform's. They could also send false health reports or alerts for
that server. Remove it from `nodes` and apply: its token stops working.

The agent opens every connection, over HTTPS to `https://nodes.<domain>`: the main server
opens no port for it. Every server also answers DNS on port 53, for `apps.<domain>` only.

## Run apps on gVisor

By default apps share the server's kernel, like any Docker container. [gVisor](https://gvisor.dev)
(Apache-2.0) gives each app a kernel of its own, so a kernel bug that an app triggers can't take
over the server.

1. In `terraform.tfvars`, set `app_runtime = "runsc"` for every server, or set `app_runtime` in
   one entry of `nodes` to try it on that server first.
2. Apply. OpenTofu installs gVisor (a pinned, checksummed package) and restarts Docker on that
   server; running apps keep running (`live-restore`).
3. Each app switches to gVisor at its next deployment: when its student deploys or restarts it,
   or when it moves.

Expect slower system calls and file access: heavy builds aren't affected (they run in BuildKit),
but apps that do a lot of disk or network I/O may be up to a few times slower. Check your
busiest apps after switching. Set `app_runtime = "runc"` and apply to go back.

FodyCloud runs gVisor with its in-memory file layer turned off (`--overlay2=none`): what an app
writes outside its volume stays on disk until its next deployment, as without gVisor, and counts
toward its disk quota rather than its memory. With gVisor's default, that layer is lost whenever
the app stops, so an app restarted after a crash or a server reboot would never be sent visitors
again.

## What you must protect

- **The OpenTofu state.** It holds every generated secret: use an encrypted remote backend.
- **`restic_password`** and, with `nodes`, **`node_restic_passwords`**. Without them the
  off-site backups can't be decrypted; with them, anyone holding the bucket credentials can read
  them. Store them in a password manager, not on the servers.
- **`secrets_key`.** It encrypts the students' environment variables, their databases' and
  caches' passwords, and the private keys of the apps' certificates and of the ACME account in
  the platform's database (XChaCha20-Poly1305, each value bound to its app and name). A copy of the database or of its backups doesn't reveal them without the key, which
  is only in the control plane's configuration, not in the backups. Keep it with the backup
  passwords: a database restored without it is unreadable. To change it, put the new key first
  and keep the old one after it (`secrets_key = "<new>,<old>"`).
- **SSH access to the servers.** It is root access to everything, student data included.
  Restrict it with `admin_ssh_cidrs` and pin `ssh_host_key`.
- **Admin accounts.** Create one per person, and reset or remove them when people leave
  ([Admin CLI](admin-cli.md)).
