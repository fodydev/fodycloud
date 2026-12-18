# Add a server in another region

This page shows how to add a server that runs student apps in another region (for example
Cameroon, next to a platform in Europe), how to check it, and how to remove a server later. The
apps already running stay where they are and keep working throughout.

You need:

- a running platform, installed as in [Install a platform](install.md), and your
  `terraform.tfvars`;
- a new VPS with Debian 13 (or Debian 12, Ubuntu 22.04+), reachable over SSH as root (or a
  user with sudo) with your key, like the first one. 2 GB of memory is enough for a few dozen
  small apps; a second disk for `/var/lib/docker` (`data_disk_device`) enables per-app disk
  limits;
- access to your DNS provider.

## How it works

The first server (the main one) keeps the control plane: the dashboard, the API, the
platform's database and every decision. The new server runs only Traefik, a PostgreSQL server
for its own apps, and the node agent. The agent connects to the main server at
`https://nodes.<domain>` with its own token, takes the builds and operations of the apps placed
on its server, and runs them there. Visitors reach each app directly on its own server: every
server answers DNS for `apps.<domain>` with the address of the app's server.

While the main server is down, the other servers keep serving their apps. A sleeping app on
another server still wakes up: that server's agent starts it from a list the main server
published shortly before (refreshed every 15 seconds), and reports it once the main server is back.
The main server stops it again if it was meanwhile stopped, suspended or moved. An agent that
restarts during the outage loses that list, and its sleeping apps stay offline until the main
server is back.

Students then choose the region when they create an app, and can move an app to another
region later. See [Regions and servers](../admin/regions-and-servers.md) in the admin guide.

## 1. Keep the main server's region

Every app records the name of the server it runs on, so the main server's names must not
change once it has apps. In `terraform.tfvars`, check `region`:

- if it's set, keep its `name` and `node` as they are;
- if it isn't, your server is the node `main-1` in the region `main`: keep that name and only
  give it a label students understand:

  ```hcl
  region = { name = "main", label = "Europe (Germany)" }
  ```

  Renaming the region or the node later strands the apps already created on the main server.

## 2. Create the new DNS records first

The new server and the agents need three names before the first apply, so their certificates
are issued on the first try. With your server's address `203.0.113.10` and the new server's
`198.51.100.20` (named `cm-1`), and your main server's node name (`main-1` here):

| Record | Value |
|---|---|
| `A nodes.<domain>` | the main server's address (`203.0.113.10`) |
| `A ns-main-1.<domain>` | the main server's address (`203.0.113.10`) |
| `A ns-cm-1.<domain>` | the new server's address (`198.51.100.20`) |

Keep the `*.apps.<domain>` wildcard for now: you replace it in step 5.

## 3. Add the server to `terraform.tfvars`

```hcl
nodes = {
  cm-1 = { host = "198.51.100.20", region = "cm", region_label = "Cameroon", data_disk_device = "/dev/sdb" }
}
```

- The key (`cm-1`) is the server's name, and `region` the region's: lower-case letters, digits
  and dashes. Choose them once, like the main server's.
- `region_label` is what students see.
- `public_ip` is the address visitors reach, if it differs from `host`. `ssh_port`,
  `server_ssh_port`, `ssh_user`, `ssh_host_key`, `swap_size_gb` and `build_concurrency` work as
  for the main server.
- Backups: by default the server backs up its apps to your `backup_s3_*` storage, in the folder
  `nodes/cm-1`. To keep them in the region, give it its own storage with `node_backup_s3` (see
  [Backups and restore](backups-and-restore.md)).

## 4. Apply

```bash
tofu -chdir=terraform apply
```

OpenTofu installs the new server (10 to 20 minutes) and updates the main one: it starts the
agents' endpoint and the apps' DNS server on every server. The apps keep running; the dashboard
is unavailable for a few seconds while the control plane restarts.

Store the new server's backup password with the main one's:

```bash
tofu -chdir=terraform output -json node_restic_passwords
```

Check that both servers answer DNS for the apps (each returns the address of the app's server):

```bash
dig +short <an existing app>.apps.<domain> @203.0.113.10
dig +short <an existing app>.apps.<domain> @198.51.100.20
```

Both return `203.0.113.10`. Nothing? Allow port 53 (UDP and TCP) in your provider's firewall.

## 5. Delegate `apps.<domain>` to your servers

At your DNS provider, replace the `*.apps.<domain>` wildcard with one `NS` record per server:

| Record | Value |
|---|---|
| `NS apps.<domain>` | `ns-main-1.<domain>` |
| `NS apps.<domain>` | `ns-cm-1.<domain>` |

`tofu -chdir=terraform output dns_records` lists every record the platform needs. Apps keep
answering during the change: resolvers that still have the wildcard's answer get the main
server's address, which is still right for every existing app.

To check, `dig +short NS apps.<domain>` lists both servers.

## 6. Check the new server

1. Sign in to `https://admin.<domain>` and open **Regions and servers**: `cm-1` is listed,
   **active**, with a last contact under a minute ago, and the region **Cameroon** is
   **open**.
2. The **Status** page shows `cm-1`'s health report within a few minutes.
3. As a student, create an app and choose **Cameroon** in the **Region** list: it builds and
   runs on `cm-1`, and `dig +short <app>.apps.<domain>` returns `198.51.100.20`.

The new region is open to students as soon as its server reports. To prepare it first, close
it in the admin panel's **Regions and servers** card right after the apply (existing apps
aren't affected), and open it when you're ready.

## Keep apps off the main server

The main server holds the Docker socket and every platform secret, so an app that escapes its
container there reaches everything. Once you have other servers, you can keep students' apps off
it:

1. In `terraform.tfvars`, set `apps_on_control_plane = false` (it needs at least one server in
   `nodes`), then apply.
2. The main server is now always drained: no new app goes there, and admins can't activate it.
   Its region stays open only if another server is in it.
3. Move the apps still on it: in the admin panel, **Regions and servers**, under the main
   server's row, **Apps still on *server***.

Set it back to `true` and apply to allow apps again; the server then stays drained until an admin
selects **Activate**.

## Remove a server

1. In the admin panel, **drain** the server: it gets no new apps.
2. Move each of its apps to another server (**Move an app**). Each student gets an email.
3. Save its backup password (`tofu -chdir=terraform output -json node_restic_passwords`) if
   you want to keep its backups: the next apply forgets it.
4. Remove the server from `nodes`, remove its `NS` and `A ns-<node>` records, and run
   `tofu -chdir=terraform apply`. Its agent can no longer connect.
5. Delete the VPS. Its backups stay in the backup storage (`nodes/<node>`, or its own storage)
   until you delete them.

A server that is lost (its disk or provider gone) can't be drained: see
[Rebuild a lost node](backups-and-restore.md#rebuild-a-lost-node).

## Related

- [Addresses, DNS and certificates](addresses-and-tls.md#apps-on-several-servers)
- [Security model](security.md#servers-in-other-regions)
- [Monitoring and incidents](incidents.md#a-server-stops-reporting)
