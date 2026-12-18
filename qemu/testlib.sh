# shellcheck shell=bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Shared by the test suites (smoke, e2e, cluster, upgrade); sourced, needs $HERE.
#
# - remote, check, section and finish are the test vocabulary;
# - connection settings come from .work/net.env (written by run-vm.sh);
#   variables already set in the environment win;
# - the VM is locked for the duration of the suite (run-vm.sh / destroy-vm.sh
#   refuse to touch it), released automatically when the suite exits;
# - every section checks that the VM was not rebooted or replaced meanwhile.

if [[ -f "$HERE/.work/net.env" ]]; then
  while IFS='=' read -r k v; do
    [[ "$k" =~ ^[A-Z_]+$ ]] && declare "NETENV_$k=$v"
  done < "$HERE/.work/net.env"
fi
NET="${NET:-${NETENV_NET:-user}}"
HOST="${HOST:-${NETENV_HOST:-127.0.0.1}}"
SSH_PORT="${SSH_PORT:-${NETENV_SSH_PORT:-2222}}"
HTTP_PORT="${HTTP_PORT:-${NETENV_HTTP_PORT:-8080}}"
HTTPS_PORT="${HTTPS_PORT:-${NETENV_HTTPS_PORT:-8443}}"
SSH_KEY="${SSH_KEY:-$HERE/.work/id_ed25519}"
DOMAIN="${DOMAIN:-fodycloud.internal}"

exec 9>"$HERE/.work/test.lock"
if ! flock -n 9; then
  echo "Another test suite is already using the VM." >&2
  exit 1
fi

_vm_boot_id() {
  ssh -q -i "$SSH_KEY" -p "$SSH_PORT" -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "root@$HOST" cat /proc/sys/kernel/random/boot_id 2>/dev/null
}
VM_BOOT_ID="$(_vm_boot_id)"
if [[ -z "$VM_BOOT_ID" ]]; then
  echo "Cannot reach the test VM over SSH at $HOST:$SSH_PORT (network: $NET)." >&2
  exit 1
fi
echo "Testing $HOST (network: $NET, domain: $DOMAIN)"

# valid_cert HOSTNAME: the certificate verifies against the local test CA (no -k).
CA_ROOT="$HERE/.work/ca/root.crt"
valid_cert() {
  for _ in $(seq 1 45); do # the first certificate is issued asynchronously after the router appears
    curl -sf --max-time 5 --cacert "$CA_ROOT" --resolve "$1:$HTTPS_PORT:$HOST" -o /dev/null "https://$1:$HTTPS_PORT/" && return 0
    sleep 2
  done
  curl -sS --max-time 5 --cacert "$CA_ROOT" --resolve "$1:$HTTPS_PORT:$HOST" -o /dev/null "https://$1:$HTTPS_PORT/" 2>&1 | tail -1
  return 1
}
issuer_of() { echo | openssl s_client -connect "$HOST:$HTTPS_PORT" -servername "$1" 2>/dev/null | openssl x509 -noout -issuer; }

# section NAME: print a header after checking the VM is still the same boot.
section() {
  local now
  now="$(_vm_boot_id)"
  if [[ "$now" != "$VM_BOOT_ID" ]]; then
    echo "ABORT: the test VM was rebooted, replaced or became unreachable during the run (boot id ${VM_BOOT_ID:0:8} -> ${now:0:8}). Results are invalid." >&2
    exit 3
  fi
  echo "== $*"
}

SSH_OPTS=(-q -i "$SSH_KEY" -p "$SSH_PORT" -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=no
  -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR)

# remote CMD…: runs a shell command on the VM as root. The command is built
# here, so local variables expand before it is sent.
# shellcheck disable=SC2029
remote() { ssh "${SSH_OPTS[@]}" "root@$HOST" "$@"; }

# check NAME CMD…: runs CMD, prints PASS or FAIL (with the last lines of its
# output), and counts the result.
PASS=0 FAIL=0
check() {
  local name="$1"; shift
  local out line
  if out="$("$@" 2>&1)"; then
    printf '  \033[32mPASS\033[0m %s\n' "$name"; PASS=$((PASS + 1))
  else
    printf '  \033[31mFAIL\033[0m %s\n' "$name"; FAIL=$((FAIL + 1))
    if [[ -n "$out" ]]; then
      tail -8 <<<"$out" | while IFS= read -r line; do printf '         %s\n' "$line"; done
    fi
  fi
}

# finish: prints the summary; the exit status is 0 only when nothing failed.
finish() {
  echo
  echo "Result: $PASS passed, $FAIL failed"
  (( FAIL == 0 ))
}

# OVERLAPPING_JOBS_SQL: deployments of one app that ran at the same time,
# one "app: id+id" line per pair. There must be none: each deploy removes
# the app's other containers, so two at once can leave the app with none.
# Counts deployments that started and either ended or are still in progress.
# shellcheck disable=SC2034 # used by e2e/30-cleanup.sh and cluster-test.sh
OVERLAPPING_JOBS_SQL="WITH d AS (SELECT id, app_id, tstzrange(started_at, COALESCE(finished_at, now())) AS r FROM deployments
  WHERE started_at IS NOT NULL AND (finished_at IS NOT NULL OR status IN ('building','deploying')))
SELECT x.app_id || ': ' || x.id || '+' || y.id FROM d x JOIN d y ON x.app_id = y.app_id AND x.id < y.id AND x.r && y.r"

# The mise shipped in the image (Dockerfile): Railpack must use it rather than
# download its own, so after an analysis the container holds exactly this one.
SHIPPED_MISE="mise-$(sed -n 's/^ARG MISE_VERSION=//p' "$(dirname "${BASH_SOURCE[0]}")/../Dockerfile")"
# sandbox_mise SERVICE: a shell command (for remote/compose_on hosts) that
# runs railpack prepare on a Node project the way the sandbox does (SERVICE's
# image, as nobody, on the build network), then lists /tmp/railpack/mise:
# the sandbox's containers are removed, so a download is only seen this way.
sandbox_mise() {
  echo "cd /opt/fodycloud && docker run --rm --user 65534:65534 --cap-drop ALL --network fodycloud-build" \
    "--entrypoint sh \$(docker inspect --format '{{.Image}}' \$(docker compose ps -q $1)) -c" \
    "'mkdir /tmp/r && echo {} >/tmp/r/package.json && HOME=/tmp railpack prepare /tmp/r --plan-out /tmp/p.json >/dev/null 2>&1; ls /tmp/railpack/mise'"
}
# only_shipped_mise "<ls output of /tmp/railpack/mise>"
only_shipped_mise() {
  local found
  found="$(grep '^mise-' <<<"$1" | tr '\n' ' ')"
  [[ "$SHIPPED_MISE" != mise- && "$found" == "$SHIPPED_MISE " ]] || { echo "shipped: $SHIPPED_MISE, found: ${found:-none}"; return 1; }
}
