# Backups and restore

FodyCloud backs up the platform database (accounts, apps, deployments, plans, env vars), the
students' databases (the `apps-postgres` server) and the apps' persistent volumes. Valkey caches
aren't backed up: they are in memory only.

| Where | What | Retention |
|---|---|---|
| `/var/backups/fodycloud/postgres-*.sql.gz` and `apps-postgres-*.sql.gz` on each server | daily `pg_dumpall`, gzip (`postgres` on the main server only) | `backup_retention_days` (7) |
| Off-site restic repository of each server (S3-compatible, encrypted) | the same dumps (tags `postgres`, `apps-postgres`) and the server's volumes `fc-vol-*` (tag `volumes`) | 7 daily, 4 weekly, 6 monthly |

Every server backs up its own apps: the main server and each server of `nodes`, each in its own
restic repository with its own password.

| Server | Repository | Password |
|---|---|---|
| The main server | `<backup_s3_endpoint>/<backup_s3_bucket>` | `tofu output -raw restic_password` |
| A node | `<backup_s3_endpoint>/<backup_s3_bucket>/nodes/<node>`, or its own storage (below) | `tofu output -json node_restic_passwords` |

`tofu output backups` shows where each server's backups go. **A repository can't be decrypted
without its password**, so keep a copy of every password outside the servers and outside the
OpenTofu state. A node can't read the main server's backup (which holds the platform database,
with students' environment variables), nor another node's.

To keep a region's backups in that region, give its node its own S3 storage in
`terraform.tfvars`; `access_key` and `secret_key` default to the `backup_s3_*` ones:

```hcl
node_backup_s3 = {
  cm-1 = { endpoint = "https://s3.example-cloud.cm", bucket = "fodycloud-backups-cm", access_key = "…", secret_key = "…" }
}
```

With one set of S3 keys for every server, a node holding them could still delete the other
servers' files (not read them). Where your provider allows it, give each node its own keys,
limited to its folder or bucket.

Backups run every night on each server (`fodycloud-backup.timer`). Admins are emailed if a
backup fails or if the weekly `restic check` finds a problem; a node's alerts go through its
agent to the main server, with the node's name in the subject. The admin panel's **Status** page
shows each server's last backup, and whether it was copied off-site.

After an app moves to another server, its data is in that server's next nightly backup; the old
server's local dumps and snapshots still hold it until their retention ends.

## Check that backups work

Run these on the server whose backups you check (the main server or a node):

```bash
ssh root@<server>
systemctl start fodycloud-backup.service && journalctl -u fodycloud-backup -n 20
/opt/fodycloud/restore.sh snapshots      # off-site snapshots
/opt/fodycloud/restore.sh check          # verify the repository
```

A successful run records its time in `/var/lib/fodycloud-host/backup-ok`: the admin panel's
**Status** page shows it for each server, and flags a server with no backup for 26 hours.

## Restore the database on the same server

Use this after data loss or a bad migration. The server and its Docker data are intact.

```bash
cd /opt/fodycloud
docker compose stop control-plane                              # no writes during the restore
/opt/fodycloud/restore.sh dump > /root/restore.sql             # latest off-site dump
#   or: zcat /var/backups/fodycloud/postgres-<stamp>.sql.gz > /root/restore.sql

docker compose exec -T postgres psql -U fodycloud -d postgres -c 'DROP DATABASE fodycloud WITH (FORCE)'
docker compose exec -T postgres psql -U fodycloud -d postgres -f - < /root/restore.sql
docker compose start control-plane
shred -u /root/restore.sql                                     # it contains secrets (env vars, hashes)
```

Errors such as `role "fodycloud" already exists` are expected: `pg_dumpall` recreates roles that
already exist.

## Restore a student's database or volume

A student asks for their data as it was on a given date. Restore it next to the live data, check
it with them, then copy it back. Run the commands on the server the app ran on at that date (the
admin panel's app page shows its server now; its deployments show where it ran before a move).

```bash
/opt/fodycloud/restore.sh snapshots                    # find the snapshot of that date (tags apps-postgres, volumes)

# Database of app ID 12 (role and database app_12): the dump holds every app's database;
# copy the part between "\connect app_12" and the next "\connect" into a new database.
/opt/fodycloud/restore.sh apps-dump <snapshot> > /root/apps.sql

# Volume of the app "my-app":
/opt/fodycloud/restore.sh volume my-app <snapshot>     # into /var/backups/fodycloud/restore/volumes/fc-vol-my-app/_data
docker run --rm -v /var/backups/fodycloud/restore/volumes/fc-vol-my-app/_data:/from:ro \
  -v fc-vol-my-app:/to busybox:1.38.0 cp -a /from/. /to/
```

An app's ID (on the main server): `docker compose exec postgres psql -U fodycloud -d fodycloud -c "SELECT id FROM apps WHERE name='my-app'"`.
Delete `/root/apps.sql` and the restored folder afterwards (`shred -u`, `rm -rf`): they hold
students' data.

## Rebuild on a new server

1. Create the VPS, then point `host` (and DNS) at it.
2. Run `tofu apply -replace=terraform_data.provision` with the **same** `restic_password`,
   `secrets_key` and `backup_s3_*` values. The platform comes up empty. Without the same
   `secrets_key`, the restored database's environment variables and database passwords can't
   be decrypted: the control plane fails on every app that has some, and on the apps'
   certificates (delete the `certificates` and `acme_account` rows to get new ones).
3. Restore the database as above.
4. Rebuild every app. Images aren't backed up, so queue a fresh build of each app; the worker
   builds them from their repositories, 2 at a time:
   ```bash
   cd /opt/fodycloud
   docker compose exec -T postgres psql -U fodycloud -d fodycloud -c \
     "UPDATE apps SET status='building', current_deployment_id=NULL WHERE status <> 'stopped';
      INSERT INTO deployments(app_id, kind, node) SELECT id, 'build', node FROM apps WHERE status = 'building';"
   ```

## Test a restore without touching production

```bash
docker run -d --name restore-test -e POSTGRES_PASSWORD=x postgres:19-alpine
# wait until initialisation is over (the server restarts once)
until [ "$(docker logs restore-test 2>&1 | grep -c 'ready to accept connections')" -ge 2 ]; do sleep 1; done
/opt/fodycloud/restore.sh dump | docker exec -i restore-test psql -q -U postgres -d postgres
docker exec restore-test psql -U postgres -d fodycloud -c 'SELECT count(*) FROM users'
docker rm -f restore-test
```

The end-to-end tests (`qemu/e2e/24-backups.sh`) run this check on every test run, and the
cluster tests (`qemu/cluster-test.sh`) restore a node's app from its own repository.

## Rebuild a lost node

1. Create the VPS and point the node's `host` at it.
2. Run `tofu apply -replace='terraform_data.node_provision["<node>"]'`. The node comes back with
   the same repository and password (both are in the OpenTofu state).
3. On the node, restore the apps' databases (the dump recreates their roles):
   ```bash
   cd /opt/fodycloud
   /opt/fodycloud/restore.sh apps-dump > /root/apps.sql
   docker compose exec -T apps-postgres sh -c 'psql -q -U "$POSTGRES_USER" -d postgres' < /root/apps.sql
   shred -u /root/apps.sql
   ```
4. On the main server, queue a new build of that node's apps (images aren't backed up):
   ```bash
   cd /opt/fodycloud
   docker compose exec -T postgres psql -U fodycloud -d fodycloud -c \
     "UPDATE apps SET status='building', current_deployment_id=NULL WHERE node='<node>' AND status <> 'stopped';
      INSERT INTO deployments(app_id, kind, node) SELECT id, 'build', node FROM apps WHERE node='<node>' AND status = 'building';"
   ```
5. Once an app with files runs again (its empty volume is created with its size limit), copy its
   files back on the node with `restore.sh volume` and the `docker run … cp -a` command above.
