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
# When the run started (UTC), for the servers' journals.
RUN_STARTED="$(date -u '+%Y-%m-%d %H:%M:%S')"

# --- The internet, as the VM sees it. Builds clone from GitHub and pull
# images and runtimes, so an outage or a very slow link fails checks that
# have nothing to do with FodyCloud. The suite says so instead of leaving it
# to a search of the journals:
# - a preflight refuses to start when the VM can't reach github.com or the
#   Docker registry, and warns when downloads are slow;
# - a watchdog checks both every 20 s: a FAIL while the internet is down is
#   marked "(network …)", finish lists the outages, and after 3 minutes
#   down the suite stops, like a rebooted VM (exit 3: results invalid).
# NET_WATCH=0 turns both off (for a VM with no internet on purpose).
NET_PROBES=(https://github.com https://registry-1.docker.io/v2/)
# NET_SPEED_URL: 10 MB of it are downloaded to measure the link (the Gradle
# distribution, which Java builds download too).
NET_SPEED_URL="${NET_SPEED_URL:-https://services.gradle.org/distributions/gradle-9.3.1-bin.zip}"
NET_STATE="$HERE/.work/net-watch.$$" # "up" or "down <since>", then the outages
_net_reachable() { # prints the first unreachable probe; status 1 if any
  local u code
  for u in "${NET_PROBES[@]}"; do
    # A VM not provisioned yet may lack curl: then it can't be checked ("skip").
    # shellcheck disable=SC2029 # the URL expands here, on purpose
    code="$(ssh "${SSH_OPTS_NET[@]}" "root@$HOST" "command -v curl >/dev/null || { echo skip; exit; }; curl -s -o /dev/null --max-time 15 -w '%{http_code}' '$u'" 2>/dev/null)"
    [[ -n "$code" && "$code" != 000 ]] || { echo "$u"; return 1; }
  done
}
SSH_OPTS_NET=(-q -i "$SSH_KEY" -p "$SSH_PORT" -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=no
  -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR)
if [[ "${NET_WATCH:-1}" != 0 ]]; then
  if ! _net_down="$(_net_reachable)"; then
    echo "ABORT: the VM can't reach $_net_down: not starting (the internet is down, or the VM has no route). NET_WATCH=0 skips this check." >&2
    exit 4
  fi
  # shellcheck disable=SC2029 # the URL expands here, on purpose
  _net_speed="$(ssh "${SSH_OPTS_NET[@]}" "root@$HOST" "command -v curl >/dev/null && curl -s -L -o /dev/null --max-time 60 -r 0-9999999 -w '%{speed_download}' '$NET_SPEED_URL'" 2>/dev/null)"
  _net_speed="${_net_speed%.*}"
  if [[ "$_net_speed" =~ ^[0-9]+$ ]] && (( _net_speed < 1000000 )); then
    echo "WARNING: the VM downloads at $((_net_speed / 1000)) kB/s: first builds may hit their time limit." >&2
  fi
  echo up >"$NET_STATE"
  # The watchdog: a subshell that writes NET_STATE and, after 3 minutes
  # down, sends the suite SIGUSR1 (handled below, once the current command
  # returns: wait loops sleep a few seconds at a time).
  (
    trap - EXIT
    # Not the suite's VM lock: this loop and its sleep outlive the suite by
    # up to 20 s, and the next suite would find the VM "in use".
    exec 9>&-
    since="" stopped="" what=""
    while kill -0 "$$" 2>/dev/null; do
      sleep 20
      now="$(date '+%H:%M:%S')"
      if down="$(_net_reachable)"; then
        if [[ -n "$since" ]]; then echo "outage $since-$now ($what unreachable)" >>"$NET_STATE.log"; since=""; fi
        echo up >"$NET_STATE"
      else
        [[ -n "$since" ]] || since="$now" what="$down"
        echo "down $since" >"$NET_STATE"
        if [[ -z "$stopped" ]] && (( $(date +%s) - $(date -d "$since" +%s) >= 180 )); then
          echo "outage $since- (still down after 3 min: suite stopped)" >>"$NET_STATE.log"
          stopped=1; kill -USR1 "$$" 2>/dev/null
        fi
      fi
    done
    rm -f "$NET_STATE" "$NET_STATE.log" # the suite ended without finish
  ) &
  NET_WATCHDOG=$!
  trap 'echo "ABORT: the internet has been down (from the VM) since $(cut -d" " -f2 "$NET_STATE"): results are invalid." >&2; exit 3' USR1
fi
# net_note: " (network: internet down since T)" while the watchdog sees an
# outage, or " (network: an outage ended at T)" within 2 minutes after one.
net_note() {
  [[ -f "$NET_STATE" ]] || return 0
  local st last end
  st="$(cat "$NET_STATE" 2>/dev/null)"
  if [[ "$st" == down* ]]; then echo " (network: internet down since ${st#down })"; return; fi
  last="$(tail -1 "$NET_STATE.log" 2>/dev/null)"; end="${last#outage *-}"; end="${end%% *}"
  if [[ "$end" =~ ^[0-9:]+$ ]] && (( $(date +%s) - $(date -d "$end" +%s) < 120 )); then
    echo " (network: an outage ended at $end)"
  fi
}
# net_stop: ends the watchdog and prints the outages it saw.
net_stop() {
  [[ -n "${NET_WATCHDOG:-}" ]] || return 0
  kill "$NET_WATCHDOG" 2>/dev/null; NET_WATCHDOG=""
  if [[ -s "$NET_STATE.log" ]]; then
    echo "Internet outages seen from the VM during the run:"; sed 's/^/  /' "$NET_STATE.log"
  fi
  rm -f "$NET_STATE" "$NET_STATE.log"
}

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
  echo "== $* ($(date '+%H:%M:%S'))"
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
    printf '  \033[31mFAIL\033[0m %s [%s]%s\n' "$name" "$(date '+%H:%M:%S')" "$(net_note)"; FAIL=$((FAIL + 1))
    if [[ -n "$out" ]]; then
      tail -8 <<<"$out" | while IFS= read -r line; do printf '         %s\n' "$line"; done
    fi
  fi
}

# collect_evidence [IP…]: after a failure, copies what explains it into
# .work/logs/<suite>-<time>/ (never committed): from each server (the VM by
# default), the journal since the run started (the platform's containers log
# there), the provisioning log and the containers; from the control plane's
# database, the end of every failed deployment's log. The e2e suite calls it
# before its cleanup deletes the apps, then finish calls it again: the
# deployments are kept from the first call, the journals from the last.
EVIDENCE_DIR=""
# shellcheck disable=SC2120 # the servers are optional (default: the VM)
collect_evidence() {
  local dir ip
  [[ -n "$EVIDENCE_DIR" ]] || EVIDENCE_DIR="$HERE/.work/logs/$(basename "$0" .sh)-$(date '+%Y%m%d-%H%M%S')"
  dir="$EVIDENCE_DIR"
  mkdir -p "$dir"
  for ip in "${@:-$HOST}"; do
    # shellcheck disable=SC2029 # the start time expands here, on purpose
    ssh "${SSH_OPTS[@]}" "root@$ip" "journalctl --since '$RUN_STARTED UTC' -o short-iso --no-pager" >"$dir/journal-$ip.txt" 2>&1
    ssh "${SSH_OPTS[@]}" "root@$ip" "cat /var/log/fodycloud/bootstrap.log; docker ps -a --format '{{.Names}} {{.Status}} {{.Image}}'" >"$dir/host-$ip.txt" 2>&1
  done
  [[ -s "$dir/failed-deployments.txt" ]] || remote "cd /opt/fodycloud && docker compose exec -T postgres psql -U fodycloud -d fodycloud -Atc \"SELECT '=== deployment ' || d.id || ' ' || a.name || ' ' || d.kind || ': ' || d.error || E'\\n' || right(d.log, 8000) FROM deployments d JOIN apps a ON a.id=d.app_id WHERE d.status='failed' ORDER BY d.id\"" \
    >"$dir/failed-deployments.txt" 2>&1
  # The product's own messages for a network failure (internal/repo,
  # internal/worker): such a failed deployment is the link, not the code.
  grep -E '^=== deployment .*(timed out contacting|could not reach|build timed out)' "$dir/failed-deployments.txt" 2>/dev/null |
    sed 's/^=== /  (network) /' | head -5
  echo "Evidence: $dir"
}

# finish [IP…]: prints the summary; the exit status is 0 only when nothing
# failed. After a failure it collects the evidence (from those servers).
# shellcheck disable=SC2120 # the servers are optional (default: the VM)
finish() {
  echo
  net_stop
  echo "Result: $PASS passed, $FAIL failed"
  (( FAIL == 0 )) && return 0
  collect_evidence "$@"
  return 1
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
