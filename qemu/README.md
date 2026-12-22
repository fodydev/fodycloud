# Local test platform (QEMU)

These scripts run a real FodyCloud platform in a Debian 13 VM on your computer, on a virtual
network that behaves like the internet, and test it end to end.

**Requirements:** Go 1.27, OpenTofu, `qemu-system-x86_64`, `qemu-img`, `genisoimage`, `jq`,
`curl`, `python3`, NetworkManager, and KVM (recommended).

## Scripts

| Script | What it does |
|---|---|
| `net-setup.sh` | **Once, as root.** Creates the virtual network, the wildcard DNS and the local CA (below). Idempotent. |
| `net-teardown.sh` | Removes everything `net-setup.sh` created. |
| `ca-init.sh` | Creates the local test CA in `.work/ca/` (called by `net-setup.sh`). |
| `run-vm.sh` | Starts the VM at `203.0.113.10` (downloads the Debian image once); `VM=et-1` or `VM=cm-1` starts another VM of the cluster. |
| `run-cluster.sh` | Starts the three VMs of the multi-region cluster (below). |
| `destroy-vm.sh` | Stops the VMs and deletes their disks (`VM=…` for one). |
| `smoke-test.sh` | Infrastructure checks: host hardening, firewall, TLS, isolation, quotas, backups. |
| `e2e-test.sh` | Product checks (about 20 minutes): build and deploy a real repository, stack review, plans, email, abuse, sleep, admin site, API, MCP, dashboard, backups, and the dashboard in headless Chromium (`e2e/browser/`, Playwright's image: needs Docker or Podman on this PC). |
| `testlib.sh` | Shared by the suites: connection settings, VM lock, `check`, `remote`, `section`, `finish`, and the internet as the VM sees it: a preflight (github.com and the Docker registry reachable, a warning under 1 MB/s) and a watchdog every 20 s that marks failures during an outage "(network …)", lists outages at the end, and stops the suite after 3 minutes down (exit 3). `NET_WATCH=0` turns both off. |
| `cluster-test.sh` | Multi-region checks on the cluster: node agents, apps built and run on other servers, an agent or the control plane going away. |
| `upgrade-test.sh` | A platform that grows: applies on `eu-1` alone with an app and its data, then adds `et-1` and `cm-1` as the operators' guide says, and checks the app, the new servers and the policy announcement (runs both applies). |
| `e2e/` | The e2e checks, one file per area, sourced in order (`NN-name.sh`), plus `lib.sh` (API/MCP helpers). |
| `test.tfvars`, `test-usernet.tfvars` | OpenTofu settings for the VM (bridge and user-mode networks). |
| `test-cluster.tfvars` | Added after `test.tfvars` for the cluster: regions `eu`, `et`, `cm` and the two nodes. |

## The virtual network

```bash
sudo qemu/net-setup.sh --delegate-apps   # or from a root shell: qemu/net-setup.sh [--user NAME] [--delegate-apps]
```

It creates a NetworkManager bridge on **203.0.113.0/24** (TEST-NET-3: never routed on the
internet, and not private, so FodyCloud treats it as public):

| Address | Role |
|---|---|
| `203.0.113.1` | your computer, the "internet" gateway (NAT to the real internet) |
| `203.0.113.2`–`.5` | extra client addresses, so tests act as different internet users |
| `203.0.113.10` | the VM, i.e. "the VPS", with real ports 22, 80 and 443 (`eu-1` in the cluster) |
| `203.0.113.11`, `.12` | the cluster's other VMs, `et-1` and `cm-1`. Traffic between the VMs crosses simulated long-distance links (+150 ms and +220 ms, 1% loss, `tc netem`); their internet and your computer are at full speed, as for a real VPS |

It also sets up:

- **Wildcard DNS:** `*.fodycloud.internal → 203.0.113.10`, through NetworkManager's dnsmasq.
  `.internal` is reserved for private use; `.local` would be answered by mDNS first.
- **With `--delegate-apps`:** `apps.fodycloud.internal` is sent to the VMs' own DNS servers
  (`.10`–`.12`), as a registrar's NS delegation would, for your computer and the VMs (so the
  test CA validates certificates on the app's own server). The tests need it: `test.tfvars`
  turns on `apps_dns`, so app names resolve only while a VM runs. `--no-delegate-apps` turns it
  off again.
- **A local certificate authority**, name-constrained to `fodycloud.internal` and trusted by your
  system (and Chromium with `libnss3-tools`; import `.work/ca/root.crt` into Firefox yourself).
  In the VM, step-ca issues certificates through the same ACME HTTP-01 flow as Let's Encrypt, so
  HTTPS is real.

QEMU runs unprivileged, on a TAP device owned by you.

## Test cycle

```bash
qemu/run-vm.sh
tofu -chdir=terraform apply -var-file=../qemu/test.tfvars
qemu/smoke-test.sh             # must end "N passed, 0 failed"
qemu/e2e-test.sh               # idem, ~20 minutes
tofu -chdir=terraform plan -detailed-exitcode -var-file=../qemu/test.tfvars   # must exit 0
qemu/destroy-vm.sh
```

- **Don't touch the VM while a suite runs.** The suites lock it (`.work/test.lock`), so
  `run-vm.sh` and `destroy-vm.sh` refuse; if the VM is rebooted anyway, the suite stops with
  `ABORT` instead of reporting false failures.
- **After a failure:** sections print the clock time and `FAIL` lines the time of the
  failure, so they match the servers' logs. The suite then saves into
  `.work/logs/<suite>-<time>/` each server's journal since the run started (the platform's
  containers log there), its provisioning log and containers, and the logs of the failed
  deployments (saved before the cleanup deletes the apps). `e2e-test.sh` also notes, after
  each part, when student A's shared session or token stops working.
- **Re-created VM, same address:** run
  `tofu -chdir=terraform apply -replace=terraform_data.provision -var-file=../qemu/test.tfvars`.
- **No NetworkManager?** `NET=user qemu/run-vm.sh` with `-var-file=../qemu/test-usernet.tfvars`:
  the VM is reached on `127.0.0.1:2222/8080/8443`, with self-signed certificates.

## Multi-region cluster

Three VMs, one per region: `eu-1` (control plane, 4 GB), `et-1` and `cm-1` (apps only, 2.5 GB
each), about 9 GB of RAM in total.

```bash
qemu/run-cluster.sh
qemu/upgrade-test.sh           # applies eu-1 alone, then the cluster; must end "N passed, 0 failed"
#   or, without the upgrade path:
#   tofu -chdir=terraform apply -replace=terraform_data.provision -var-file=../qemu/test.tfvars -var-file=../qemu/test-cluster.tfvars
qemu/cluster-test.sh           # must end "N passed, 0 failed"
qemu/smoke-test.sh && qemu/e2e-test.sh   # the control plane's server still passes alone
tofu -chdir=terraform plan -detailed-exitcode -var-file=../qemu/test.tfvars -var-file=../qemu/test-cluster.tfvars
qemu/destroy-vm.sh             # all three
```

Re-created nodes need `-replace='terraform_data.node_provision["cm-1"]'` too. Going back to the
single VM: `tofu apply` with `test.tfvars` alone removes the nodes from the state.

## Write a check

Every check is one line: `check "what is verified" COMMAND…`. It passes when the command
succeeds; on failure its last output lines are shown. Put it in the `e2e/` file of its area, or
add a new `NN-area.sh` (files run in name order and share variables). Checks that something must
fail need a positive control, so they can't pass just because a tool is missing.

- **Wait for state that settles over time** (a status, a DNS answer, a certificate) with a
  bounded loop, not a single request. But don't retry what must hold right away: an app reported
  live must serve at once, and a retry there would hide a real bug.
- **Shared limits:** most requests come from one address. A check that signs in uses
  `dash_login`, which waits out the sign-in limit (a 429 there is the limit working, not this
  part failing). A check that tests a limit uses its own address (`--interface 203.0.113.3`–`.5`).
- **When the UI moves,** grep `qemu/` for the old path or label in the same commit.

## When a run fails

Name the cause of every failure before running again; never rerun on "it's flaky":

| Kind | How it shows | What to do |
|---|---|---|
| Real bug | The failure reproduces, or the journal shows the product doing the wrong thing. | Fix the code, with a unit test. |
| Test design | The check races, or shares a limit or an account with another part. | Fix the check. |
| Stale test | The check still looks for an old page, label or field. | Update the check. |
| Network | Marked "(network …)", listed under "Internet outages", or a failed deployment flagged "(network)" in the evidence. | Rerun once the link is back; the preflight refuses to start without it. |

A cause that isn't a product bug and shows up a second time gets fixed, not rerun.

## Browse the test platform

Open `https://fodycloud.internal`. The admin panel is `https://admin.fodycloud.internal`
(`admin@fodycloud.internal`, password from `tofu -chdir=terraform output -raw admin_password`).

Test-only services (`test_fixtures = true`): **Mailpit** catches all email
(`ssh -i qemu/.work/id_ed25519 -N -L 8025:127.0.0.1:8025 root@203.0.113.10`, then
`http://localhost:8025`); **SeaweedFS** stands in for S3.
