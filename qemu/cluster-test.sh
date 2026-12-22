#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Multi-region checks on the 3-VM cluster (run-cluster.sh, then apply with
# test-cluster.tfvars): the node agents of et-1 and cm-1, apps built, run
# and managed on them through the agent, and the apps' DNS that sends
# visitors to each app's server (needs `sudo qemu/net-setup.sh
# --delegate-apps` once). ~15 minutes.
#
#   ./cluster-test.sh
#
# The control plane's VM (eu-1) is the one of testlib.sh; the nodes are
# reached on their own addresses. smoke-test.sh and e2e-test.sh still test
# eu-1 alone, and pass on the cluster too.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=qemu/testlib.sh
source "$HERE/testlib.sh"
SAMPLE_REPO="${SAMPLE_REPO:-https://github.com/heroku/node-js-getting-started}"
SAMPLE_MARKER="${SAMPLE_MARKER:-Getting Started}"
PASSWORD="cluster-password-123"
# shellcheck source=qemu/e2e/lib.sh
source "$HERE/e2e/lib.sh"
command -v jq >/dev/null || { echo "jq is required"; exit 1; }
command -v host >/dev/null || { echo "host (bind9-host) is required"; exit 1; }

[[ "$NET" == bridge ]] || { echo "The cluster needs the bridge network (sudo qemu/net-setup.sh)." >&2; exit 1; }
declare -A NODE_BOOT
for n in et-1 cm-1; do
  NODE_BOOT[$n]="$(on "$n" cat /proc/sys/kernel/random/boot_id 2>/dev/null)"
  [[ -n "${NODE_BOOT[$n]}" ]] || { echo "Cannot reach node $n at ${SERVER_IP[$n]} over SSH: run qemu/run-cluster.sh and apply test-cluster.tfvars." >&2; exit 1; }
done
# csection NAME: section, plus the nodes' boot IDs.
csection() {
  local n
  for n in et-1 cm-1; do
    if [[ "$(on "$n" cat /proc/sys/kernel/random/boot_id 2>/dev/null)" != "${NODE_BOOT[$n]}" ]]; then
      echo "ABORT: node $n was rebooted, replaced or became unreachable during the run. Results are invalid." >&2
      exit 3
    fi
  done
  section "$@"
}
# visit_settled: a visit once Traefik has noticed a stopped container (it
# reacts to Docker events after a short throttle, 502 meanwhile).
visit_settled() {
  local out
  for _ in $(seq 1 15); do
    out="$(visit "$1")"
    [[ "$(tail -1 <<<"$out")" == *" 502" ]] || break
    sleep 1
  done
  printf '%s' "$out"
}
app_container_on() { on "$1" "docker ps --filter label=fodycloud.app=$2 --format '{{.Names}}' | head -1"; }

# One admin for the whole suite (its token works on /v1/admin only).
fc admin create-admin --email "cluster-admin@$DOMAIN" >/dev/null 2>&1 || true
TOK_ADM="$(fc admin create-admin-token --email "cluster-admin@$DOMAIN" --name cluster)"

csection "Cluster: nodes and their agents"
for n in et-1 cm-1; do
  check "$n: node agent, Traefik, BuildKit and apps' PostgreSQL running" compose_on "$n" \
    "ps --status running --format '{{.Service}}' | sort | tr '\n' ' ' | grep -qx 'apps-dns apps-postgres buildkitd node-agent socket-proxy traefik '"
  check "$n: holds no platform secret (database, Valkey, SMTP)" on "$n" \
    "grep -qx 'POSTGRES_PASSWORD=' /opt/fodycloud/.env && grep -qx 'VALKEY_PASSWORD=' /opt/fodycloud/.env && grep -qx 'SMTP_HOST=' /opt/fodycloud/.env && ! test -e /opt/fodycloud/test-ca/root_ca_key"
done
for n in et-1 cm-1; do
  check "$n: no control plane, platform database or Valkey" compose_on "$n" \
    "ps -a --format '{{.Service}}' | grep -Ex 'control-plane|postgres|valkey' && exit 1 || exit 0"
done
# The agents start before the primary is provisioned and retry with a
# backoff of up to 30 s, so give them a few rounds to report.
for _ in $(seq 1 45); do [[ "$(seen_nodes)" == "cm-1 et-1" ]] && break; sleep 2; done
check "both agents report to the control plane (heartbeat < 1 min)" bash -c \
  '[[ "$1" == "cm-1 et-1" ]] || { echo "nodes seen: $1"; exit 1; }' _ \
  "$(seen_nodes)"
CP_VERSION="$(fc version 2>/dev/null | awk '{print $NF}')"
check "the agents run the control plane's version ($CP_VERSION)" bash -c \
  '[[ -n "$2" && "$1" == "$2 $2" ]] || { echo "agents: $1"; exit 1; }' _ \
  "$(psql_cp "SELECT string_agg(agent_version, ' ' ORDER BY name) FROM nodes WHERE NOT is_primary")" "$CP_VERSION"
check "regions eu, et and cm exist, with their labels" bash -c '[[ "$1" == "cm:Cameroon et:Ethiopia eu:Europe" ]] || { echo "$1"; exit 1; }' _ \
  "$(psql_cp "SELECT string_agg(name || ':' || label, ' ' ORDER BY name) FROM regions")"
# The simulated links slow down traffic between the VMs only. A TCP connect
# takes one round trip (best of 5, in ms).
connect_ms() { for _ in 1 2 3 4 5; do curl -s -o /dev/null --max-time 5 -w '%{time_connect}\n' "http://$1/"; done | sort -n | head -1 | awk '{print int($1 * 1000)}'; }
check "cm-1 is ~220 ms away from eu-1 (simulated link)" bash -c '(( $1 >= 180 )) || { echo "$1 ms"; exit 1; }' _ \
  "$(remote "$(declare -f connect_ms); connect_ms 203.0.113.12")"
check "...but this PC reaches cm-1 at full speed, like its internet" bash -c '(( $1 < 50 )) || { echo "$1 ms"; exit 1; }' _ \
  "$(connect_ms 203.0.113.12)"
# (GET / answers 404 there: only the TLS handshake matters.)
check "nodes.$DOMAIN has a valid certificate (the agents' endpoint)" \
  curl -s -o /dev/null --max-time 10 --cacert "$CA_ROOT" --resolve "nodes.$DOMAIN:443:$HOST" "https://nodes.$DOMAIN/"
check "the agents' endpoint refuses a request without token (401)" bash -c \
  '[[ "$(curl -s -o /dev/null -w "%{http_code}" --cacert "$1" --resolve "nodes.$2:443:$3" -X POST "https://nodes.$2/v1/poll")" == 401 ]]' _ "$CA_ROOT" "$DOMAIN" "$HOST"
check "...and a wrong token (401)" bash -c \
  '[[ "$(curl -s -o /dev/null -w "%{http_code}" --cacert "$1" --resolve "nodes.$2:443:$3" -H "Authorization: Bearer fcn_wrong" -X POST -d "{}" "https://nodes.$2/v1/poll")" == 401 ]]' _ "$CA_ROOT" "$DOMAIN" "$HOST"
check "nodes.$DOMAIN serves only the agents' API (no dashboard)" bash -c \
  '[[ "$(curl -s -o /dev/null -w "%{http_code}" --cacert "$1" --resolve "nodes.$2:443:$3" "https://nodes.$2/")" == 404 ]]' _ "$CA_ROOT" "$DOMAIN" "$HOST"

csection "Cluster: a student chooses the region"
C_EMAIL="cluster@$DOMAIN"
fc admin create-user --email "$C_EMAIL" >/dev/null 2>&1 || true
fc admin set-plan --email "$C_EMAIL" --plan student --note cluster >/dev/null
TOK_C="$(fc admin create-token --email "$C_EMAIL" --name cluster --scopes apps:read,apps:write)"
for a in c-cm c-et c-eu; do api DELETE "/v1/apps/$a?confirm=$a" "$TOK_C" >/dev/null; done # leftovers
STATIC='{"language":"static","framework":"static"}'
SPOON=https://github.com/octocat/Spoon-Knife
check "an unknown region is refused (422)" expect 422 \
  "$(api POST /v1/apps "$TOK_C" "{\"name\":\"c-xx\",\"repo_url\":\"$SPOON\",\"region\":\"mars\"}")" 'unknown region'
check "create an app in region cm -> 202, region cm" expect 202 \
  "$(api POST /v1/apps "$TOK_C" "{\"name\":\"c-cm\",\"repo_url\":\"$SAMPLE_REPO\",\"branch\":\"main\",\"region\":\"cm\"}")" '"region":"cm"'
check "...placed on node cm-1" test "$(psql_cp "SELECT node FROM apps WHERE name='c-cm'")" = cm-1
check "an app without a region stays in eu, on eu-1" expect 202 \
  "$(api POST /v1/apps "$TOK_C" "{\"name\":\"c-eu\",\"repo_url\":\"$SPOON\",\"branch\":\"main\",\"stack\":$STATIC}")" '"region":"eu"'
check "a static site in region et (built on et-1)" expect 202 \
  "$(api POST /v1/apps "$TOK_C" "{\"name\":\"c-et\",\"repo_url\":\"$SPOON\",\"branch\":\"main\",\"stack\":$STATIC,\"region\":\"et\"}")" '"region":"et"'

csection "Cluster: build and run on cm-1 through its agent"
check "the repository is analysed on cm-1 (review)" test "$(wait_status c-cm "$TOK_C" review)" = review
DET="$(detection_of c-cm "$TOK_C")"
check "...with the mise shipped in the image (no download on cm-1)" only_shipped_mise \
  "$(on cm-1 "$(sandbox_mise node-agent)")"
check "...detected Node.js · Node server" bash -c 'jq -e ".detected and .language==\"node\"" <<<"$1" >/dev/null' _ "$DET" \
  || build_log c-cm "$TOK_C" | tail -15
check "confirm the stack -> build queued" expect 200 "$(api PUT /v1/apps/c-cm/stack "$TOK_C" "$(jq -c .suggested <<<"$DET")")" '"kind":"build"'
START=$(date +%s); ST="$(wait_deploy c-cm "$TOK_C")"
echo "  build + deploy on cm-1 finished in $(( $(date +%s) - START ))s with status: $ST"
check "the deployment reaches running" test "$ST" = running || build_log c-cm "$TOK_C" | tail -40
check "the build log came back from cm-1 (install, build and start-up steps)" bash -c 'grep -q "npm" <<<"$1" && (( $(wc -l <<<"$1") > 20 ))' _ "$(build_log c-cm "$TOK_C")"
CM_CONT="$(app_container_on cm-1 c-cm)"
check "the app's container runs on cm-1" test -n "$CM_CONT"
check "...and not on eu-1 or et-1" bash -c '[[ -z "$1" && -z "$2" ]]' _ \
  "$(remote "docker ps -aq --filter label=fodycloud.app=c-cm")" "$(on et-1 "docker ps -aq --filter label=fodycloud.app=c-cm")"
check "the image was built on cm-1 (its own builder)" bash -c '[[ -n "$1" && -z "$2" ]]' _ \
  "$(on cm-1 "docker images -q --filter reference=fodycloud/app-c-cm")" "$(remote "docker images -q --filter reference=fodycloud/app-c-cm")"
check "the app answers on cm-1 (203.0.113.12)" answers_on 203.0.113.12 "c-cm.apps.$DOMAIN"
check "plan limits applied on cm-1 (1 CPU, 1 GiB)" bash -c '[[ "$1" == "1000000000 1073741824" ]] || { echo "$1"; exit 1; }' _ \
  "$(on cm-1 "docker inspect $CM_CONT --format '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}}'")"
check "runtime logs come back from cm-1" expect 200 "$(api GET "/v1/apps/c-cm/logs?tail=20" "$TOK_C")" 'log'
# cm-1 runs its apps on gVisor (test-cluster.tfvars: app_runtime = "runsc").
check "cm-1 runs the app with gVisor (runsc)" test "$(on cm-1 "docker inspect $CM_CONT --format '{{.HostConfig.Runtime}}'")" = runsc
# /proc/version, not dmesg: apps drop CAP_SYSLOG, under gVisor too.
check "...in a kernel of its own (gVisor's /proc/version)" bash -c 'grep -qi gvisor <<<"$1" || { echo "$1"; exit 1; }' _ "$(on cm-1 "docker exec $CM_CONT cat /proc/version 2>&1")"
check "...while eu-1 runs its apps with runc (positive control)" test "$(remote "docker inspect \$(docker ps -q --filter label=fodycloud.app=c-eu | head -1) --format '{{.HostConfig.Runtime}}'")" = runc
fc admin set-plan --email "$C_EMAIL" --plan research --note cluster >/dev/null
check "a plan change reaches the gVisor app in place (2 CPUs, 4 GiB)" bash -c '[[ "$1" == "2000000000 4294967296" ]] || { echo "$1"; exit 1; }' _ \
  "$(on cm-1 "docker inspect $CM_CONT --format '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}}'")"
fc admin set-plan --email "$C_EMAIL" --plan student --note cluster >/dev/null
check "the health check reaches a gVisor app (set to /)" expect 200 "$(api PUT /v1/apps/c-cm/health-check "$TOK_C" '{"path":"/"}')" '"health_check_path":"/"'
api POST /v1/apps/c-cm/restart "$TOK_C" >/dev/null
check "...the restart goes live" test "$(wait_deploy c-cm "$TOK_C")" = running
check "...after the probe passed in the app" bash -c 'grep -q "==> Health check passed (200)" <<<"$1" || { tail -15 <<<"$1"; exit 1; }' _ "$(build_log c-cm "$TOK_C")"
api PUT /v1/apps/c-cm/health-check "$TOK_C" '{"path":""}' >/dev/null
CM_CONT="$(app_container_on cm-1 c-cm)"
check "the static site in et reaches running" test "$(wait_deploy c-et "$TOK_C")" = running
check "...its container runs on et-1" test -n "$(app_container_on et-1 c-et)"
check "...and answers on et-1 (203.0.113.11)" answers_on 203.0.113.11 "c-et.apps.$DOMAIN" "Fork me"
check "the eu app runs on eu-1" test "$(wait_deploy c-eu "$TOK_C")" = running
check "...with a valid certificate on eu-1" valid_cert "c-eu.apps.$DOMAIN"

csection "Cluster: the apps' DNS (every server answers for apps.$DOMAIN)"
for ip in 203.0.113.10 203.0.113.11 203.0.113.12; do
  check "DNS on $ip: c-cm -> cm-1, c-et -> et-1, c-eu -> eu-1" bash -c '[[ "$1" == "203.0.113.12 203.0.113.11 203.0.113.10" ]] || { echo "$1"; exit 1; }' _ \
    "$(dns_a "$ip" "c-cm.apps.$DOMAIN") $(dns_a "$ip" "c-et.apps.$DOMAIN") $(dns_a "$ip" "c-eu.apps.$DOMAIN")"
done
check "...an unknown app -> the control plane's server (its 'No app here' page)" test "$(dns_a 203.0.113.12 "nope-$RANDOM.apps.$DOMAIN")" = 203.0.113.10
check "apps.$DOMAIN lists the three servers as name servers" bash -c '[[ "$1" == "ns-cm-1.$2. ns-et-1.$2. ns-eu-1.$2." ]] || { echo "$1"; exit 1; }' _ \
  "$(host -t NS "apps.$DOMAIN" 203.0.113.11 | awk '/name server/ {print $NF}' | sort | tr '\n' ' ' | sed 's/ $//')" "$DOMAIN"
check "...and answers nothing outside it (no open resolver)" bash -c 'host -W 3 -t A example.org 203.0.113.12 | grep -q REFUSED'
check "this PC resolves c-cm through the delegation (cm-1)" bash -c '[[ "$(getent ahostsv4 "$1" | awk "NR==1 {print \$1}")" == 203.0.113.12 ]]' _ "c-cm.apps.$DOMAIN"
compose_on et-1 stop apps-dns >/dev/null 2>&1
check "et-1's DNS stopped: it no longer answers (control)" bash -c '[[ -z "$1" ]]' _ "$(dns_a 203.0.113.11 "c-cm.apps.$DOMAIN")"
check "...the other servers still answer" bash -c '[[ "$1" == "203.0.113.12 203.0.113.12" ]] || { echo "$1"; exit 1; }' _ \
  "$(dns_a 203.0.113.10 "c-cm.apps.$DOMAIN") $(dns_a 203.0.113.12 "c-cm.apps.$DOMAIN")"
check "...and visitors still reach c-et on et-1" answers_on 203.0.113.11 "c-et.apps.$DOMAIN" "Fork me"
compose_on et-1 start apps-dns >/dev/null 2>&1
for _ in $(seq 1 15); do [[ -n "$(dns_a 203.0.113.11 "c-cm.apps.$DOMAIN")" ]] && break; sleep 2; done
check "et-1's DNS answers again after a restart (its zone kept)" test "$(dns_a 203.0.113.11 "c-cm.apps.$DOMAIN")" = 203.0.113.12
check "a custom domain of c-cm points to cm-1's IP for an apex record" expect 200 \
  "$(api POST /v1/apps/c-cm/domains "$TOK_C" '{"hostname":"cluster-shop.example.com"}' >/dev/null; api GET /v1/apps/c-cm/domains/cluster-shop.example.com "$TOK_C")" 'A record cluster-shop.example.com → 203.0.113.12'
api DELETE /v1/apps/c-cm/domains/cluster-shop.example.com "$TOK_C" >/dev/null

csection "Cluster: storage on cm-1"
check "add a PostgreSQL database -> 202" expect 202 "$(api POST /v1/apps/c-cm/services/postgres "$TOK_C")" '"kind":"postgres"'
C_ID="$(psql_cp "SELECT id FROM apps WHERE name='c-cm'")"
check "the database is in cm-1's own PostgreSQL" compose_on cm-1 \
  "exec -T apps-postgres psql -U fcadmin -d fcadmin -tAc \"SELECT 1 FROM pg_database WHERE datname='app_$C_ID'\" | grep -qx 1"
check "...not in eu-1's" bash -c '[[ -z "$1" ]]' _ \
  "$(remote "cd /opt/fodycloud && docker compose exec -T apps-postgres psql -U fcadmin -d fcadmin -tAc \"SELECT 1 FROM pg_database WHERE datname='app_$C_ID'\"")"
check "add a volume -> 202 (created on cm-1)" expect 202 "$(api POST /v1/apps/c-cm/services/volume "$TOK_C")" '"path":"/data"'
check "the volume fc-vol-c-cm is on cm-1" on cm-1 "docker volume inspect fc-vol-c-cm >/dev/null"
# The restart is a deployment (blue/green): wait for it, not just for an
# answer, which the old container still gives.
check "restart -> a restart deployment" expect 202 "$(api POST /v1/apps/c-cm/restart "$TOK_C")" '"kind":"restart"'
check "...reaches running" test "$(wait_deploy c-cm "$TOK_C")" = running
check "after the restart the app runs with its volume mounted" on cm-1 \
  "docker inspect \$(docker ps -q --filter label=fodycloud.app=c-cm | head -1) --format '{{range .Mounts}}{{.Name}} {{end}}' | grep -q fc-vol-c-cm"

csection "Cluster: stop, start, and an agent that goes away"
check "stop -> 202" expect 202 "$(api POST /v1/apps/c-cm/stop "$TOK_C")" '"stopped"'
check "...no app container running on cm-1" bash -c '[[ -z "$1" ]]' _ "$(app_container_on cm-1 c-cm)"
# cm-1's Traefik sends the visitors of a stopped app to its agent, which
# forwards them to the control plane's page.
check "a visitor of the stopped app gets the 'offline' page, from cm-1" bash -c \
  '[[ "$(tail -1 <<<"$1")" == "203.0.113.12 503" ]] && grep -q "is offline" <<<"$1" || { tail -1 <<<"$1"; exit 1; }' _ "$(visit_settled "c-cm.apps.$DOMAIN")"
api POST /v1/apps/c-cm/start "$TOK_C" >/dev/null
check "start -> the app answers on cm-1 again" answers_on 203.0.113.12 "c-cm.apps.$DOMAIN"
# Asleep (as the idle rule leaves it: container stopped, status sleeping), a
# visit through cm-1 wakes it up on cm-1.
api POST /v1/apps/c-cm/stop "$TOK_C" >/dev/null
# The stop is asynchronous: wait for its container, as the first stop's check
# above does.
for _ in $(seq 30); do [[ -z "$(app_container_on cm-1 c-cm)" ]] && break; sleep 2; done
psql_cp "UPDATE apps SET status='sleeping' WHERE name='c-cm'" >/dev/null
check "a visit to the sleeping app through cm-1 gets 'Waking up'" bash -c \
  '[[ "$(tail -1 <<<"$1")" == "203.0.113.12 503" ]] && grep -q "Waking up" <<<"$1" || { tail -1 <<<"$1"; exit 1; }' _ "$(visit_settled "c-cm.apps.$DOMAIN")"
check "...and wakes it: it answers from cm-1" answers_on 203.0.113.12 "c-cm.apps.$DOMAIN"
check "...status running again" test "$(psql_cp "SELECT status FROM apps WHERE name='c-cm'")" = running
compose_on cm-1 restart node-agent >/dev/null 2>&1
sleep 5
check "after the agent restarts, operations work again (logs)" expect 200 "$(api GET "/v1/apps/c-cm/logs?tail=5" "$TOK_C")" 'log'
compose_on cm-1 stop node-agent >/dev/null 2>&1
T0=$(date +%s); OUT="$(api GET "/v1/apps/c-cm/logs?tail=5" "$TOK_C")"; T1=$(date +%s)
check "agent stopped: a clear 503 'can't be reached' (not a 500)" expect 503 "$OUT" "can't be reached"
check "...within 45 s ($(( T1 - T0 )) s)" test $(( T1 - T0 )) -le 45
check "...and the app itself keeps serving visitors" answers_on 203.0.113.12 "c-cm.apps.$DOMAIN"
check "...and cm-1's DNS keeps answering for it" test "$(dns_a 203.0.113.12 "c-cm.apps.$DOMAIN")" = 203.0.113.12
compose_on cm-1 start node-agent >/dev/null 2>&1
for _ in $(seq 1 30); do [[ "$(status_of "$(api GET "/v1/apps/c-cm/logs?tail=5" "$TOK_C")")" == 200 ]] && break; sleep 2; done
check "agent back: operations work again" expect 200 "$(api GET "/v1/apps/c-cm/logs?tail=5" "$TOK_C")" 'log'

csection "Cluster: the control plane restarts during a build on cm-1"
api POST /v1/apps/c-cm/deploy "$TOK_C" >/dev/null
for _ in $(seq 1 60); do [[ "$(body_of "$(api GET /v1/apps/c-cm/deployments "$TOK_C")" | jq -r '.deployments[0].status')" == building ]] && break; sleep 2; done
sleep 10 # the build is running on cm-1
remote "cd /opt/fodycloud && docker compose restart control-plane" >/dev/null 2>&1
for _ in $(seq 1 60); do [[ "$(status_of "$(api GET /v1/apps/c-cm "$TOK_C")")" == 200 ]] && break; sleep 2; done
check "the interrupted build is marked failed (interrupted by a restart)" bash -c \
  'jq -e ".deployments[0].status == \"failed\" and (.deployments[0].error | test(\"interrupted\"))" <<<"$1" >/dev/null || { jq -c ".deployments[0]" <<<"$1"; exit 1; }' _ \
  "$(body_of "$(api GET /v1/apps/c-cm/deployments "$TOK_C")")"
sleep 20 # the agent's next polls report the orphaned build, which the control plane cancels
check "the previous version keeps serving on cm-1" answers_on 203.0.113.12 "c-cm.apps.$DOMAIN"
check "a new deployment is accepted" expect 202 "$(api POST /v1/apps/c-cm/deploy "$TOK_C")" '"kind":"build"'
check "...and reaches running" test "$(wait_deploy c-cm "$TOK_C")" = running

csection "Cluster: regions for students, and admins who close and drain them"
check "GET /v1/regions lists eu, et and cm, open, each with a latency probe" bash -c \
  'jq -e "[.regions[] | select(.status==\"open\") | .name + \"=\" + .ping_url] | sort == [\"cm=https://cm-1.ping.apps.$2/\", \"et=https://et-1.ping.apps.$2/\", \"eu=https://eu-1.ping.apps.$2/\"]" <<<"$1" >/dev/null || { echo "$1"; exit 1; }' \
  _ "$(body_of "$(api GET /v1/regions "$TOK_C")")" "$DOMAIN"
# ping SERVER: the probe as the dashboard's page sends it, through the
# delegated DNS and with a certificate of the test CA: "<ip> <status> <allowed origin>".
ping_probe() {
  curl -s --max-time 10 --cacert "$CA_ROOT" -H "Origin: https://dashboard.$DOMAIN" -D - -o /dev/null -w '%{remote_ip} %{http_code}\n' \
    "https://$1.ping.apps.$DOMAIN/" | awk 'tolower($1)=="access-control-allow-origin:" {o=$2} /^[0-9.]+ [0-9]+$/ {r=$0} END {gsub("\r","",o); print r, o}'
}
for n in eu-1 et-1 cm-1; do
  for _ in $(seq 1 40); do OUT="$(ping_probe "$n")"; [[ "$OUT" == "${SERVER_IP[$n]} 204 "* ]] && break; sleep 3; done
  check "$n's probe answers 204 from $n, HTTPS, for the dashboard only" bash -c '[[ "$1" == "$2" ]] || { echo "got: $1"; exit 1; }' \
    _ "$OUT" "${SERVER_IP[$n]} 204 https://dashboard.$DOMAIN"
done
check "a server answers only its own probe (eu-1 asked for cm-1's: 404)" bash -c \
  '[[ "$(curl -s -o /dev/null -w "%{http_code}" -k --resolve "cm-1.ping.apps.$1:443:203.0.113.10" "https://cm-1.ping.apps.$1/")" == 404 ]]' _ "$DOMAIN"
check "the dashboard's CSP lets its page time the probes" bash -c \
  'curl -s -D - -o /dev/null --cacert "$1" "https://dashboard.$2/login" | grep -qi "^content-security-policy:.*connect-src '"'"'self'"'"' https://\*\.ping\.apps\.$2"' _ "$CA_ROOT" "$DOMAIN"

# The dashboard: the picker, and an app created in et with it.
DJAR="$(mktemp)"
dash -o /dev/null --data-urlencode "email=$C_EMAIL" --data-urlencode "password=$PASSWORD" "$DASH/login"
APPS_PAGE="$(dash "$DASH/apps")"
check "the New app page offers the three regions" bash -c \
  'grep -q "data-region-picker" <<<"$1" && [[ "$(grep -o "<option value=\"[a-z]*\" data-ping=" <<<"$1" | wc -l)" == 3 ]]' _ "$(dash "$DASH/apps/new")"
check "...and the apps list shows each app's region" bash -c 'grep -q "<th>Region</th>" <<<"$1" && grep -q "<td>Cameroon</td>" <<<"$1"' _ "$APPS_PAGE"
api DELETE "/v1/apps/c-dash?confirm=c-dash" "$TOK_C" >/dev/null
check "creating an app in et from the dashboard -> its page" bash -c '[[ "$1" == "303 $2/apps/c-dash"* ]]' _ \
  "$(dash -o /dev/null -w '%{http_code} %{redirect_url}' --data-urlencode name=c-dash --data-urlencode "repo_url=$SPOON" \
     --data-urlencode branch=main --data-urlencode region=et "$DASH/apps")" "$DASH"
check "...placed on et-1" test "$(psql_cp "SELECT node FROM apps WHERE name='c-dash'")" = et-1
check "...and its page shows the region" bash -c 'grep -q "<dt>Region</dt><dd>Ethiopia</dd>" <<<"$1"' _ "$(dash "$DASH/apps/c-dash")"

# MCP: list_regions, and create_app in a region.
mcp_c() { mcp "$TOK_C" "{\"jsonrpc\":\"2.0\",\"id\":9,\"method\":\"tools/call\",\"params\":{\"name\":\"$1\",\"arguments\":$2}}" | jq -r '.result.content[0].text'; }
check "MCP list_regions lists the three regions" bash -c 'jq -e "[.regions[].name] | sort == [\"cm\",\"et\",\"eu\"]" <<<"$1" >/dev/null' _ "$(mcp_c list_regions '{}')"
api DELETE "/v1/apps/c-mcp?confirm=c-mcp" "$TOK_C" >/dev/null
check "MCP create_app with region cm -> on cm-1" bash -c 'jq -e ".app.region == \"cm\"" <<<"$1" >/dev/null || { echo "$1"; exit 1; }' _ \
  "$(mcp_c create_app "{\"name\":\"c-mcp\",\"repo_url\":\"$SPOON\",\"region\":\"cm\"}")"
check "...placed on cm-1" test "$(psql_cp "SELECT node FROM apps WHERE name='c-mcp'")" = cm-1

# The student plan allows 5 apps: free c-dash and c-mcp's places before the
# refusals below, which must come from the region, not the quota.
for a in c-dash c-mcp; do api DELETE "/v1/apps/$a?confirm=$a" "$TOK_C" >/dev/null; done

# Admins: close a region, drain a server (API, CLI, panel).

check "GET /v1/admin/nodes lists the three servers, all reachable" bash -c \
  'jq -e "[.nodes[] | select(.reachable) | .name] | sort == [\"cm-1\",\"et-1\",\"eu-1\"]" <<<"$1" >/dev/null || { echo "$1"; exit 1; }' \
  _ "$(body_of "$(api GET /v1/admin/nodes "$TOK_ADM")")"
check "a student token can't use the admin endpoints" bash -c '[[ "$1" == 401 || "$1" == 403 ]]' _ \
  "$(status_of "$(api PUT /v1/admin/regions/cm "$TOK_C" '{"status":"closed"}')")"
check "close cm (admin API)" expect 200 "$(api PUT /v1/admin/regions/cm "$TOK_ADM" '{"status":"closed"}')" '"closed"'
check "...a new app in cm is refused (422)" expect 422 \
  "$(api POST /v1/apps "$TOK_C" "{\"name\":\"c-xx\",\"repo_url\":\"$SPOON\",\"region\":\"cm\"}")" "doesn't accept new apps"
check "...the picker no longer offers cm" bash -c '! grep -q "<option value=\"cm\"" <<<"$1" && grep -q "<option value=\"et\"" <<<"$1"' _ "$(dash "$DASH/apps/new")"
check "...and c-cm keeps serving on cm-1" answers_on 203.0.113.12 "c-cm.apps.$DOMAIN"
check "reopen cm (admin API)" expect 200 "$(api PUT /v1/admin/regions/cm "$TOK_ADM" '{"status":"open"}')" '"open"'
check "drain cm-1 (CLI)" bash -c 'grep -q "server cm-1 is now draining" <<<"$1"' _ "$(fc admin set-node --name cm-1 --status draining)"
check "...a new app in cm is refused: no server accepts it (403)" expect 403 \
  "$(api POST /v1/apps "$TOK_C" "{\"name\":\"c-xx\",\"repo_url\":\"$SPOON\",\"region\":\"cm\"}")" 'no server accepts new apps'
check "...the CLI lists cm-1 as draining" bash -c 'grep -qE "^  cm-1[[:space:]]+draining" <<<"$1" || { echo "$1"; exit 1; }' _ "$(fc admin nodes)"
AJAR2="$(mktemp)"; ADMS="https://admin.$DOMAIN"
curl -s --cacert "$CA_ROOT" -b "$AJAR2" -c "$AJAR2" -H "Origin: $ADMS" -o /dev/null \
  --data-urlencode "email=cluster-admin@$DOMAIN" --data-urlencode "password=$PASSWORD" "$ADMS/login"
PANEL="$(curl -s --cacert "$CA_ROOT" -b "$AJAR2" "$ADMS/servers")"
check "the admin panel lists regions and servers, cm-1 draining" bash -c \
  'grep -q "Move an app" <<<"$1" && grep -q "cm-1" <<<"$1" && grep -q "et-1" <<<"$1" && grep -q ">Activate<" <<<"$1"' _ "$PANEL"
check "activate cm-1 from the panel" bash -c '[[ "$1" == 303* ]]' _ \
  "$(curl -s --cacert "$CA_ROOT" -b "$AJAR2" -H "Origin: $ADMS" -o /dev/null -w '%{http_code}' --data name=cm-1 --data status=active "$ADMS/nodes/status")"
check "...cm takes new apps again" test "$(psql_cp "SELECT status FROM nodes WHERE name='cm-1'")" = active
rm -f "$DJAR" "$AJAR2"

csection "Cluster: the status page, the servers' health and their copies"
for n in et-1 cm-1; do on "$n" systemctl start fodycloud-backup.service; done
remote systemctl start fodycloud-backup.service
cstatus() { curl -s --max-time 15 --cacert "$CA_ROOT" "https://status.$DOMAIN/status.json"; }
# wait_cstatus JQ-FILTER [TRIES]: until status.<domain> matches (snapshots every
# 30 s, health reports every minute, a server silent for 2 minutes is down).
wait_cstatus() {
  local out
  for _ in $(seq 1 "${2:-30}"); do
    out="$(cstatus)"
    jq -e "$1" <<<"$out" >/dev/null 2>&1 && return 0
    sleep 5
  done
  jq -c '[.regions[]? | {name, status, components: [.components[] | {id, status}]}]' <<<"$out" 2>/dev/null || echo "$out" | head -c 500
  return 1
}
check "status.<domain> lists Europe, then Cameroon and Ethiopia" wait_cstatus '[.regions[].name] == ["eu","cm","et"]'
check "...every region operational, backups included" wait_cstatus \
  'all(.regions[]; .status == "operational" and any(.components[]; .id == "backups" and .status == "operational"))'
check "...and lists the copies of et-1 and cm-1" bash -c \
  'jq -e "[.copies[].url] | sort == [\"https://cm-1.status.apps.$2/\", \"https://et-1.status.apps.$2/\"]" <<<"$1" >/dev/null || { echo "$1" | jq -c .copies; exit 1; }' \
  _ "$(cstatus)" "$DOMAIN"
# copy SERVER: its copy of the page through the delegated DNS, HTTPS with the test CA: "<ip> <status>" + body.
copy_of() { curl -s --max-time 10 --cacert "$CA_ROOT" -w '\n%{remote_ip} %{http_code}' "https://$1.status.apps.$DOMAIN/"; }
for n in et-1 cm-1; do
  for _ in $(seq 1 30); do OUT="$(copy_of "$n")"; [[ "$(tail -1 <<<"$OUT")" == "${SERVER_IP[$n]} 200" ]] && break; sleep 3; done
  check "$n serves its copy over HTTPS, from $n" bash -c '[[ "$(tail -1 <<<"$1")" == "$2 200" ]] && grep -q "A copy served by the server in" <<<"$1" || { tail -1 <<<"$1"; exit 1; }' \
    _ "$OUT" "${SERVER_IP[$n]}"
done
check "a server answers only its own copy (eu-1 asked for cm-1's: not the page)" bash -c \
  '! curl -s -k --resolve "cm-1.status.apps.$1:443:203.0.113.10" "https://cm-1.status.apps.$1/" | grep -q "FodyCloud status"' _ "$DOMAIN"
DIAG="$(body_of "$(api GET /v1/admin/status "$TOK_ADM")")"
check "the admin diagnostics have every server's report: DNS, PostgreSQL, backup" bash -c \
  'jq -e "[.servers[] | select(.health.dns == true and .health.apps_db == true and .health.backup_ok != null and .health.disk_percent > 0) | .name] | sort == [\"cm-1\",\"et-1\",\"eu-1\"]" <<<"$1" >/dev/null || { jq -c "[.servers[] | {name, health, problems}]" <<<"$1"; exit 1; }' _ "$DIAG"
check "...and each node's round trip to the control plane" bash -c \
  'jq -e "[.servers[] | select(.primary | not) | select(.health.rtt_ms > 0)] | length == 2" <<<"$1" >/dev/null || { jq -c "[.servers[] | {name, rtt: .health.rtt_ms}]" <<<"$1"; exit 1; }' _ "$DIAG"

# cm-1 goes silent: Cameroon's hosting is down, on the page and for admins.
compose_on cm-1 stop node-agent >/dev/null 2>&1
check "cm-1's agent stopped: Cameroon's hosting is down within 3 minutes" wait_cstatus \
  '(.regions[] | select(.name=="cm") | .components[] | select(.id=="hosting") | .status) == "down" and (.regions[] | select(.name=="et") | .status) == "operational"' 40
check "...the admins see cm-1 unreachable" bash -c 'jq -e ".servers[] | select(.name==\"cm-1\") | .problems | any(startswith(\"unreachable\"))" <<<"$1" >/dev/null' _ \
  "$(body_of "$(api GET /v1/admin/status "$TOK_ADM")")"
check "...its apps keep serving visitors" answers_on 203.0.113.12 "c-cm.apps.$DOMAIN"
compose_on cm-1 start node-agent >/dev/null 2>&1
check "cm-1's agent back: Cameroon is operational again" wait_cstatus '(.regions[] | select(.name=="cm") | .status) == "operational"'

# The control plane goes down: the copies keep the last status, and say how old it is.
remote "cd /opt/fodycloud && docker compose stop control-plane" >/dev/null 2>&1
check "control plane stopped: status.<domain> is unreachable" bash -c '! curl -sf --max-time 10 --cacert "$1" "https://status.$2/status.json" >/dev/null' _ "$CA_ROOT" "$DOMAIN"
for _ in $(seq 1 40); do OUT="$(copy_of cm-1)"; grep -q "hasn't reported since" <<<"$OUT" && break; sleep 5; done
check "...cm-1's copy says the main server hasn't reported, served in Cameroon" bash -c \
  'grep -q "hasn.t reported since .*served by the server in Cameroon. This server is up." <<<"$1" && [[ "$(tail -1 <<<"$1")" == "203.0.113.12 200" ]] || { tail -3 <<<"$1"; exit 1; }' _ "$OUT"
remote "cd /opt/fodycloud && docker compose up -d --wait control-plane" >/dev/null 2>&1
check "control plane back: status.<domain> is live again" wait_cstatus '.regions | length == 3'
for _ in $(seq 1 20); do grep -q "hasn't reported" <<<"$(copy_of cm-1)" || break; sleep 5; done
check "...and cm-1's copy is fresh again" bash -c '! grep -q "hasn.t reported" <<<"$1"' _ "$(copy_of cm-1)"

# An incident in Cameroon: on the page, and for students with an app there only.
INC="$(api POST /v1/admin/incidents "$TOK_ADM" '{"kind":"incident","title":"Cluster: slow builds in Cameroon","impact":"degraded","regions":["cm"],"body":"Looking into it."}')"
check "admin posts an incident for cm" expect 202 "$INC" '"id"'
check "...Cameroon shows degraded on the page, the others don't" wait_cstatus \
  '(.regions[] | select(.name=="cm") | .status) == "degraded" and (.regions[] | select(.name=="et") | .status) == "operational"'
SJAR="$(mktemp)"
curl -s --cacert "$CA_ROOT" -b "$SJAR" -c "$SJAR" -H "Origin: https://dashboard.$DOMAIN" -o /dev/null \
  --data-urlencode "email=$C_EMAIL" --data-urlencode "password=$PASSWORD" "https://dashboard.$DOMAIN/login"
check "...the cluster student (an app in cm) sees the banner" bash -c \
  'grep -q "Ongoing incident in Cameroon:</strong> Cluster: slow builds in Cameroon" <<<"$1"' _ "$(curl -s --cacert "$CA_ROOT" -b "$SJAR" "https://dashboard.$DOMAIN/apps")"
fc admin create-user --email "cluster-solo@$DOMAIN" >/dev/null 2>&1 || true
SJAR2="$(mktemp)"
curl -s --cacert "$CA_ROOT" -b "$SJAR2" -c "$SJAR2" -H "Origin: https://dashboard.$DOMAIN" -o /dev/null \
  --data-urlencode "email=cluster-solo@$DOMAIN" --data-urlencode "password=$PASSWORD" "https://dashboard.$DOMAIN/login"
SOLO="$(curl -s --cacert "$CA_ROOT" -b "$SJAR2" "https://dashboard.$DOMAIN/apps")"
check "...a student with no app in cm doesn't" bash -c 'grep -q "New app" <<<"$1" && ! grep -q "slow builds in Cameroon" <<<"$1"' _ "$SOLO"
check "admin resolves it" expect 202 "$(api POST "/v1/admin/incidents/$(body_of "$INC" | jq -r .id)/updates" "$TOK_ADM" '{"status":"resolved","body":"Fixed."}')"
check "...Cameroon is operational again" wait_cstatus '(.regions[] | select(.name=="cm") | .status) == "operational"'
rm -f "$SJAR" "$SJAR2"

csection "Cluster: moving apps between regions, with their data"
# on_server SERVER CMD…: a shell command on any server (eu-1 too).
nothing_of() { # nothing_of SERVER APP: no container, volume, database or image of the app there
  local id; id="$(app_id "$2")"
  on_server "$1" "! docker ps -aq --filter label=fodycloud.app=$2 | grep -q . && ! docker volume inspect fc-vol-$2 >/dev/null 2>&1 &&
    ! docker images -q --filter reference=fodycloud/app-$2 | grep -q . &&
    ! (cd /opt/fodycloud && docker compose exec -T apps-postgres psql -U fcadmin -d fcadmin -tAc \"SELECT 1 FROM pg_database WHERE datname='app_$id'\" | grep -q 1)"
}
move_log() { body_of "$(api GET "/v1/apps/$1/deployments/$2/log" "$TOK_C")" | jq -r .log; }

# c-et (et-1) gets a volume and a database with data.
api POST /v1/apps/c-et/services/volume "$TOK_C" >/dev/null
api POST /v1/apps/c-et/services/postgres "$TOK_C" >/dev/null
check "c-et gets a volume and a database (restart)" test "$(wait_deploy c-et "$TOK_C")" = running
seed et-1 c-et from-et
ET_DATA="$(data_of et-1 c-et)"
check "...with 5 MB of files and a table on et-1" bash -c '[[ "$1" =~ ^[0-9a-f]{32}\ from-et$ ]] || { echo "$1"; exit 1; }' _ "$ET_DATA"

# The student moves it to Cameroon through the API, submitting twice at
# once (a double click, a retry): one move only. (Through cat: api's curl
# writes -o /dev/stdout, which reopens a file and overwrites its start.)
M1="$(mktemp)"; M2="$(mktemp)"
api POST /v1/apps/c-et/move "$TOK_C" '{"region":"cm","confirm":"c-et"}' | cat >"$M1" & P1=$!
api POST /v1/apps/c-et/move "$TOK_C" '{"region":"cm","confirm":"c-et"}' | cat >"$M2" & P2=$!
wait "$P1" "$P2"
MOVE="$(cat "$M1")"; OTHER="$(cat "$M2")"
[[ "$(status_of "$MOVE")" == 202 ]] || { MOVE="$(cat "$M2")"; OTHER="$(cat "$M1")"; }
rm -f "$M1" "$M2"
check "the student moves c-et to cm -> 202, a deployment of kind move" expect 202 "$MOVE" '"kind":"move"'
# Refused as busy (422), or by the hourly limit (403) when it checked after
# the first one committed: either way, one move.
refused_move() { expect 422 "$1" "wait for the app's current deployment" >/dev/null || expect 403 "$1" "once an hour"; }
check "...the same request at the same time is refused (one move at a time)" refused_move "$OTHER"
check "...one move in the database" test "$(psql_cp "SELECT count(*) FROM deployments d JOIN apps a ON a.id=d.app_id WHERE a.name='c-et' AND d.kind='move'")" = 1
MOVE_ID="$(body_of "$MOVE" | jq -r .id)"
check "...while it builds on cm-1, c-et still answers from et-1" answers_on 203.0.113.11 "c-et.apps.$DOMAIN" "Fork me"
check "...a second move meanwhile is refused" expect 422 "$(api POST /v1/apps/c-et/move "$TOK_C" '{"region":"eu","confirm":"c-et"}')" "wait for the app's current deployment"
check "the move reaches running" test "$(wait_deploy c-et "$TOK_C")" = running
check "...c-et is in cm, on cm-1" bash -c '[[ "$1" == cm-1 && "$2" == cm ]] || { echo "$1 $2"; exit 1; }' _ \
  "$(psql_cp "SELECT node FROM apps WHERE name='c-et'")" "$(body_of "$(api GET /v1/apps/c-et "$TOK_C")" | jq -r .region)"
check "...visitors reach it on cm-1 (DNS followed, certificate from cm-1)" answers_on 203.0.113.12 "c-et.apps.$DOMAIN" "Fork me"
check "...with the same files and rows" bash -c '[[ "$1" == "$2" ]] || { echo "on cm-1: $2, on et-1 before: $1"; exit 1; }' _ "$ET_DATA" "$(data_of cm-1 c-et)"
check "...and et-1 holds nothing of it any more" nothing_of et-1 c-et
LOG="$(move_log c-et "$MOVE_ID")"
check "the move's log says how long the app was offline" bash -c 'grep -q "offline for" <<<"$1" || { tail -20 <<<"$1"; exit 1; }' _ "$LOG"
echo "    $(grep -o 'offline for [^)]*' <<<"$LOG")"
check "rollback after a move: no image of cm-1 to go back to (422)" expect 422 "$(api POST /v1/apps/c-et/rollback "$TOK_C")" "no previous successful deployment"
check "moving again within the hour is refused (403)" expect 403 "$(api POST /v1/apps/c-et/move "$TOK_C" '{"region":"et","confirm":"c-et"}')" "once an hour"
check "moving to its own region is refused (422)" expect 422 "$(api POST /v1/apps/c-et/move "$TOK_C" '{"region":"cm","confirm":"c-et"}')" "already in this region"

# c-cm (cm-1, volume and database) moves to Europe from the dashboard: to
# the control plane's own server. It has a custom domain (verified directly:
# no test name resolves outside the platform's), served over HTTP while its
# certificate is pending (the test CA only signs the platform's names), on
# whichever server the app runs.
CUSTOM="shop-$RANDOM.cluster-custom.test"
custom_on() { # custom_on IP: the app answers its custom domain there
  local out
  for _ in $(seq 1 15); do
    out="$(curl -s --max-time 10 --resolve "$CUSTOM:80:$1" -w '\n%{http_code}' "http://$CUSTOM/")"
    [[ "$(tail -1 <<<"$out")" == 200 ]] && grep -q "$SAMPLE_MARKER" <<<"$out" && return 0
    sleep 3
  done
  echo "HTTP $(tail -1 <<<"$out")"; return 1
}
CM_CONT="$(on cm-1 "docker ps -q --filter label=fodycloud.app=c-cm")"
psql_cp "INSERT INTO domains(app_id, hostname, verified) SELECT id, '$CUSTOM', true FROM apps WHERE name='c-cm'" >/dev/null
check "a verified custom domain is served on cm-1 over HTTP within seconds" custom_on 203.0.113.12
check "...without restarting the app" test "$(on cm-1 "docker ps -q --filter label=fodycloud.app=c-cm")" = "$CM_CONT"
check "...its HTTPS is pending, with the reason" bash -c 'jq -e ".https == \"pending\" and (.https_detail | length > 0)" <<<"$1" >/dev/null || { echo "$1"; exit 1; }' _ \
  "$(body_of "$(api GET "/v1/apps/c-cm/domains/$CUSTOM" "$TOK_C")")"
seed cm-1 c-cm from-cm
CM_DATA="$(data_of cm-1 c-cm)"
MJAR="$(mktemp)"
mdash() { curl -s --max-time 30 --cacert "$CA_ROOT" -b "$MJAR" -c "$MJAR" -H "Origin: $DASH" "$@"; }
mdash -o /dev/null --data-urlencode "email=$C_EMAIL" --data-urlencode "password=$PASSWORD" "$DASH/login"
check "the app's page offers a Region card with the other regions" bash -c \
  'grep -q "id=\"region\"" <<<"$1" && grep -q "<option value=\"eu\">" <<<"$1" && ! grep -q "<option value=\"cm\">Cameroon" <<<"$(sed -n "/id=\"region\"/,/<\/section>/p" <<<"$1")"' _ "$(mdash "$DASH/apps/c-cm/advanced")"
check "moving c-cm to eu from the dashboard -> its page, move started" bash -c '[[ "$1" == "303 "*"/apps/c-cm "*"Move+started"* ]] || { echo "$1"; exit 1; }' _ \
  "$(mdash -o /dev/null -w '%{http_code} %{redirect_url} %header{set-cookie}' --data region=eu --data confirm=c-cm "$DASH/apps/c-cm/move")"
check "...the deployments list says where it goes" bash -c 'grep -q "move to Europe" <<<"$1"' _ "$(mdash "$DASH/apps/c-cm/logs")"
check "...it reaches running" test "$(wait_deploy c-cm "$TOK_C")" = running
check "...on eu-1, answering there" answers_on 203.0.113.10 "c-cm.apps.$DOMAIN"
check "...with the same files and rows" bash -c '[[ "$1" == "$2" ]] || { echo "on eu-1: $2, on cm-1 before: $1"; exit 1; }' _ "$CM_DATA" "$(data_of eu-1 c-cm)"
check "...and cm-1 holds nothing of it any more" nothing_of cm-1 c-cm
check "...its custom domain follows it to eu-1" custom_on 203.0.113.10
check "...and leaves cm-1" bash -c '[[ "$(curl -s -o /dev/null -w "%{http_code}" --max-time 10 --resolve "$1:80:203.0.113.12" "http://$1/")" == 30[18] ]]' _ "$CUSTOM"
psql_cp "DELETE FROM domains WHERE hostname='$CUSTOM'" >/dev/null
rm -f "$MJAR"

# A move that fails after the app stopped: cm-1's agent dies during the
# copy of c-eu (eu-1). The app starts again on eu-1 with its data, and cm-1
# is emptied once its agent is back.
api POST /v1/apps/c-eu/services/volume "$TOK_C" >/dev/null
check "c-eu gets a volume (restart)" test "$(wait_deploy c-eu "$TOK_C")" = running
remote "d=\$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-c-eu) && head -c 40000000 /dev/urandom > \"\$d/blob\""
EU_SUM="$(remote "md5sum < \$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-c-eu)/blob | cut -c1-32")"
# Stop cm-1's agent as soon as c-eu stops on eu-1 (the copy starts). A
# polling loop: "docker events | head -1" would only return at docker's next
# event, after the move.
( remote "timeout 900 sh -c 'until [ -z \"\$(docker ps -q --filter label=fodycloud.app=c-eu --filter status=running)\" ]; do sleep 0.5; done'" >/dev/null 2>&1
  compose_on cm-1 stop node-agent >/dev/null 2>&1 ) &
WATCH=$!
sleep 2
FAILING="$(api POST /v1/apps/c-eu/move "$TOK_C" '{"region":"cm","confirm":"c-eu"}')"
check "c-eu's move to cm starts" expect 202 "$FAILING"
# The watcher ends once c-eu stopped on eu-1 and cm-1's agent is stopped.
wait "$WATCH" 2>/dev/null
c_eu_runs() { remote "docker ps -q --filter label=fodycloud.app=c-eu --filter status=running | grep -q ."; }
for _ in $(seq 1 60); do c_eu_runs && break; sleep 3; done
check "cm-1's agent dies during the copy: c-eu runs again on eu-1 (within 3 min)" c_eu_runs
# Its name pointed to cm-1 from the end of the build; it points back to eu-1
# as soon as c-eu runs there again (eu-1's zone is rewritten every 10 s),
# not minutes later, once cm-1 (its agent down) has been emptied.
for _ in $(seq 1 10); do [[ "$(dns_a 203.0.113.10 "c-eu.apps.$DOMAIN")" == 203.0.113.10 ]] && break; sleep 2; done
check "...and its name points back to eu-1 at once (eu-1's DNS, within 20 s)" bash -c '[[ "$1" == 203.0.113.10 ]] || { echo "got: $1"; exit 1; }' _ \
  "$(dns_a 203.0.113.10 "c-eu.apps.$DOMAIN")"
check "...the move ends failed" test "$(wait_deploy c-eu "$TOK_C")" = failed
check "...saying why, and that the app stays on eu-1" bash -c 'grep -q "Move FAILED" <<<"$1" && grep -q "The app runs again on eu-1" <<<"$1" || { tail -15 <<<"$1"; exit 1; }' _ \
  "$(move_log c-eu "$(body_of "$FAILING" | jq -r .id)")"
check "...c-eu is still on eu-1 and answers there" bash -c '[[ "$1" == eu-1 || -z "$1" ]]' _ "$(psql_cp "SELECT node FROM apps WHERE name='c-eu'")"
check "...with its files" test "$(remote "md5sum < \$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-c-eu)/blob | cut -c1-32")" = "$EU_SUM"
compose_on cm-1 start node-agent >/dev/null 2>&1
# Visitors: cm-1's DNS answers from the last list its agent fetched (kept
# on purpose, so names resolve while the control plane is down), where c-eu
# is still on cm-1; resolvers asking cm-1 get it until its agent is back and
# their cache expires (60 s). eu-1's DNS was right at once (above).
TRIES=40 check "...visitors reach it on eu-1 once cm-1's agent is back" answers_on 203.0.113.10 "c-eu.apps.$DOMAIN" "Fork me"
for _ in $(seq 1 60); do nothing_of cm-1 c-eu 2>/dev/null && break; sleep 5; done
check "cm-1's agent back: what the move left on cm-1 is removed (within 5 min)" nothing_of cm-1 c-eu

# Admins empty a drained server: drain cm-1, move c-et off it to et-1 (no
# hourly limit for admins), its data still intact after a second trip.
api PUT /v1/admin/nodes/cm-1 "$TOK_ADM" '{"status":"draining"}' >/dev/null
check "a drained server lists the apps to move off it" bash -c 'jq -e ".nodes[] | select(.name==\"cm-1\") | .app_names == [\"c-et\"]" <<<"$1" >/dev/null || { jq -c ".nodes" <<<"$1"; exit 1; }' _ \
  "$(body_of "$(api GET /v1/admin/nodes "$TOK_ADM")")"
check "an admin can't move an app to a draining server" expect 422 "$(api POST /v1/admin/apps/c-eu/move "$TOK_ADM" '{"node":"cm-1"}')" "draining"
check "the admin moves c-et to et-1 -> 202" expect 202 "$(api POST /v1/admin/apps/c-et/move "$TOK_ADM" '{"node":"et-1"}')" '"kind":"move"'
check "...it reaches running on et-1" test "$(wait_deploy c-et "$TOK_C")" = running
check "...answers there" answers_on 203.0.113.11 "c-et.apps.$DOMAIN" "Fork me"
check "...with the same files and rows, after two trips" bash -c '[[ "$1" == "$2" ]] || { echo "now: $2, at first: $1"; exit 1; }' _ "$ET_DATA" "$(data_of et-1 c-et)"
check "...cm-1 is empty" bash -c 'jq -e ".nodes[] | select(.name==\"cm-1\") | .apps == 0" <<<"$1" >/dev/null' _ "$(body_of "$(api GET /v1/admin/nodes "$TOK_ADM")")"
check "a student token can't use the admin move" expect 403 "$(api POST /v1/admin/apps/c-et/move "$TOK_C" '{"node":"cm-1"}')"

# A stopped app moves stopped (an admin emptying a server must not start
# what its student, the unused-app rule or a suspension stopped): c-eu
# (eu-1, volume) to et-1, then its student starts it there.
check "the student stops c-eu" expect 202 "$(api POST /v1/apps/c-eu/stop "$TOK_C")"
check "the admin moves the stopped c-eu to et-1 -> 202" expect 202 "$(api POST /v1/admin/apps/c-eu/move "$TOK_ADM" '{"node":"et-1"}')" '"kind":"move"'
check "...the move ends (running)" test "$(wait_deploy c-eu "$TOK_C")" = running
check "...c-eu is on et-1, still stopped" bash -c '[[ "$1" == et-1 && "$2" == stopped ]] || { echo "$1 $2"; exit 1; }' _ \
  "$(psql_cp "SELECT node FROM apps WHERE name='c-eu'")" "$(body_of "$(api GET /v1/apps/c-eu "$TOK_C")" | jq -r .status)"
check "...no container of it runs on et-1" on et-1 "! docker ps -q --filter label=fodycloud.app=c-eu --filter status=running | grep -q ."
check "...its files are on et-1" test "$(on et-1 "md5sum < \$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-c-eu)/blob | cut -c1-32")" = "$EU_SUM"
check "...and eu-1 holds nothing of it any more" nothing_of eu-1 c-eu
check "the student starts c-eu on et-1" expect 202 "$(api POST /v1/apps/c-eu/start "$TOK_C")"
check "...it is deployed there (running)" test "$(wait_deploy c-eu "$TOK_C")" = running
check "...and answers on et-1" answers_on 203.0.113.11 "c-eu.apps.$DOMAIN" "Fork me"
api PUT /v1/admin/nodes/cm-1 "$TOK_ADM" '{"status":"active"}' >/dev/null

csection "Cluster: each server backs up its apps off-site"
# Every server has its own restic repository and password: et-1 in the main
# storage's folder nodes/et-1, cm-1 in its own bucket (node_backup_s3 in
# test-cluster.tfvars); SeaweedFS is published on eu-1 for them.
check "eu-1's nightly backup succeeds" remote "systemctl start fodycloud-backup.service"
for n in et-1 cm-1; do
  check "$n's nightly backup succeeds, off-site" on "$n" "systemctl start fodycloud-backup.service && journalctl -u fodycloud-backup -n 5 --no-pager | grep -q 'Off-site backup done'"
done
# From a node, the path its backups take (eu-1's firewall lets only the
# nodes reach the published port).
s3_has() { [[ "$(on et-1 "curl -s -o /dev/null -w '%{http_code}' http://203.0.113.10:8333/$1/config")" == 200 ]]; }
check "et-1's repository is in the main storage's folder nodes/et-1" s3_has fodycloud-backups/test/nodes/et-1
check "cm-1's repository is in its own bucket" s3_has fodycloud-backups-cm/test
# The nodes reach it (above); anyone else is dropped by eu-1's firewall.
check "the test storage's port is closed to other addresses" bash -c \
  '! curl -s -m 5 -o /dev/null http://203.0.113.10:8333/'
check "et-1's snapshots hold its apps' databases and volumes, under its name" on et-1 \
  "/opt/fodycloud/restore.sh snapshots | grep -qE ' et-1 +apps-postgres' && /opt/fodycloud/restore.sh snapshots | grep -qE ' et-1 +volumes'"
check "...c-et's files come back from et-1's repository" bash -c '[[ "$1" == "${2%% *}" ]] || { echo "restored: $1, live: $2"; exit 1; }' _ \
  "$(on et-1 "/opt/fodycloud/restore.sh volume c-et >/dev/null && md5sum < /var/backups/fodycloud/restore/volumes/fc-vol-c-et/_data/blob | cut -c1-32; rm -rf /var/backups/fodycloud/restore")" \
  "$(data_of et-1 c-et)"
check "...and its database rows" on et-1 "/opt/fodycloud/restore.sh apps-dump | grep -q '^from-et'"
# Each password opens its own repository only (the snapshots above are the
# positive control).
check "et-1's password can't open the main server's repository" on et-1 \
  "source /opt/fodycloud/config/host.env && docker run --rm --env-file /opt/fodycloud/config/backup.env -e RESTIC_REPOSITORY=s3:http://203.0.113.10:8333/fodycloud-backups/test \$RESTIC_IMAGE snapshots 2>&1 | grep -q 'wrong password'"
check "the main server's repository is intact next to the nodes' folder" remote "/opt/fodycloud/restore.sh check >/dev/null 2>&1"
offsite_reported() {
  jq -e '[.servers[] | select(.health.backup_offsite != null) | .name] | sort == ["cm-1","et-1","eu-1"]' <<<"$(body_of "$(api GET /v1/admin/status "$TOK_ADM")")" >/dev/null
}
for _ in $(seq 1 30); do offsite_reported && break; sleep 5; done
check "the admins see each server's off-site backup (within 2.5 min)" offsite_reported
# A node's failing backup emails the admins through its agent: et-1's
# configuration points to the main repository, whose password it hasn't.
on et-1 "cp -p /opt/fodycloud/config/backup.env /root/backup.env.keep &&
  sed -i 's#^RESTIC_REPOSITORY=.*#RESTIC_REPOSITORY=s3:http://203.0.113.10:8333/fodycloud-backups/test#' /opt/fodycloud/config/backup.env"
check "a misconfigured backup fails on et-1 (control)" on et-1 \
  "! systemctl start fodycloud-backup.service && journalctl -u fodycloud-backup -n 30 --no-pager | grep -q 'wrong password'"
on et-1 "mv /root/backup.env.keep /opt/fodycloud/config/backup.env"
backup_mail() {
  remote "curl -s 'http://127.0.0.1:8025/api/v1/search?query=subject:%22Backup%20failed%22'" |
    jq -e '[.messages[]? | select(.Subject | contains("[et-1] Backup failed"))] | length > 0' >/dev/null
}
for _ in $(seq 1 24); do backup_mail && break; sleep 5; done
check "...and the admins get an email \"[et-1] Backup failed…\" (within 2 min)" backup_mail

csection "Cluster: the control plane's certificates"
# With apps_dns, the control plane gets one wildcard for the apps' names
# (DNS-01, answered by every server's apps DNS) and sends it to every server
# in a Traefik file (service.ServerTLS): no server asks for an app's own.
san_of() { echo | openssl s_client -connect "$1:443" -servername "$2" -CAfile "$CA_ROOT" 2>/dev/null | openssl x509 -noout -ext subjectAltName 2>/dev/null; }
check "the apps' wildcard certificate is issued" test "$(psql_cp "SELECT status FROM certificates WHERE kind='wildcard'")" = issued
check "...et-1's probe is served with it" bash -c 'grep -q "DNS:\*\.ping\.apps\.$2" <<<"$1" || { echo "$1"; exit 1; }' _ "$(san_of 203.0.113.11 "et-1.ping.apps.$DOMAIN")" "$DOMAIN"
check "...an app on cm-1 too" bash -c 'grep -q "DNS:\*\.apps\.$2" <<<"$1" || { echo "$1"; exit 1; }' _ "$(san_of 203.0.113.12 "c-et.apps.$DOMAIN")" "$DOMAIN"
check "...each server's copy of the file is private (mode 600)" on cm-1 "test \$(stat -c %a /opt/fodycloud/traefik/dynamic/fodycloud-apps-tls.yml) = 600"
check "...and no server's Traefik requested an app's certificate" bash -c '! on cm-1 "cd /opt/fodycloud && docker compose logs --no-color traefik 2>&1" | grep -q "acme.*c-et\.apps"'
check "a node sends ACME challenges to the control plane (any host, over HTTP)" bash -c \
  'curl -si --max-time 10 --resolve "x.example.org:80:203.0.113.11" http://x.example.org/.well-known/acme-challenge/none | grep -qi "^cache-control: no-store"'
check "...other HTTP requests are still redirected to HTTPS (control)" bash -c \
  '[[ "$(curl -s -o /dev/null -w "%{http_code}" --max-time 10 --resolve "c-et.apps.$1:80:203.0.113.12" "http://c-et.apps.$1/")" == 30[18] ]]' _ "$DOMAIN"

csection "Cluster: deleting apps cleans their node"
check "no two deployments of an app ever ran at the same time (all nodes)" bash -c '[[ -z "$1" ]] || { echo "overlapping (app: deployments): $1"; exit 1; }' _ \
  "$(psql_cp "$OVERLAPPING_JOBS_SQL" | tr '\n' ' ')"
for a in c-cm c-et c-eu; do api DELETE "/v1/apps/$a?confirm=$a" "$TOK_C" >/dev/null; done
check "no container, volume or database of c-cm left on cm-1" on cm-1 \
  "! docker ps -aq --filter label=fodycloud.app=c-cm | grep -q . && ! docker volume inspect fc-vol-c-cm >/dev/null 2>&1 && \
   ! (cd /opt/fodycloud && docker compose exec -T apps-postgres psql -U fcadmin -d fcadmin -tAc \"SELECT 1 FROM pg_database WHERE datname='app_$C_ID'\" | grep -q 1)"
check "no container of c-et left on et-1" on et-1 "! docker ps -aq --filter label=fodycloud.app=c-et | grep -q ."
# Smoke and e2e run next on eu-1 and count the admins (alert emails, "the
# last admin can't be removed"): leave only the ones they expect.
fc admin remove-admin --email "cluster-admin@$DOMAIN" >/dev/null
finish "${SERVER_IP[@]}"
