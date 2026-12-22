# shellcheck shell=bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Helpers for the e2e sections, and for cluster-test.sh and upgrade-test.sh
# (sourced after testlib.sh).

# fc ARGS…: runs the fodycloud CLI inside the control-plane container
# (FC_NEW_PASSWORD = the test password, for create-user / create-admin).
fc() { remote "cd /opt/fodycloud && docker compose exec -T -e FC_NEW_PASSWORD='$PASSWORD' control-plane fodycloud $*"; }
# api METHOD PATH TOKEN [JSON] -> prints "<status>\n<body>"
api() {
  # -S: curl's own error (timeout, connection refused) when there is no answer.
  local args=(-sSk --max-time 60 -o /dev/stdout -w '\n%{http_code}' -X "$1" --resolve "api.$DOMAIN:$HTTPS_PORT:$HOST"
    -H "Authorization: Bearer $3" "https://api.$DOMAIN:$HTTPS_PORT$2")
  [[ $# -ge 4 ]] && args+=(-H 'Content-Type: application/json' --data "$4")
  curl "${args[@]}"
}
status_of() { tail -1 <<<"$1"; }
# Dashboard forms answer with several cookies (a cleared session or OAuth
# state, then the one-shot message), and curl's %header{set-cookie} prints
# only the first. Pass -D "$HDRS" to curl, then set_cookies prints every
# Set-Cookie of that reply on one line.
# Temporary files, removed when the suite ends. Only the main shell removes
# them: under `set -u`, a subshell (a pipeline, a $(…)) that stops on an
# error runs the EXIT trap too, and once deleted student A's cookie jar in
# the middle of the run.
TMP_FILES=()
trap '[[ $BASHPID == "$$" ]] && rm -f -- "${TMP_FILES[@]}"' EXIT
HDRS="$(mktemp)"; TMP_FILES+=("$HDRS")
set_cookies() { sed -n 's/^[Ss]et-[Cc]ookie: //p' "$HDRS" | tr -d '\r' | paste -sd' ' -; }
body_of() { sed '$d' <<<"$1"; }
expect() { # expect STATUS "<api output>" [grep-pattern]
  local st; st="$(status_of "$2")"
  [[ "$st" == "$1" ]] || { echo "status $st, expected $1: $(body_of "$2")"; return 1; }
  [[ -z "${3:-}" ]] || grep -q -- "$3" <<<"$(body_of "$2")" || { echo "body does not match '$3': $(body_of "$2")"; return 1; }
}
# mcp TOKEN JSON-RPC-BODY -> response body (SSE "data:" lines unwrapped)
mcp() {
  local auth=(); [[ -n "$1" ]] && auth=(-H "Authorization: Bearer $1")
  curl -sk --max-time 60 --resolve "mcp.$DOMAIN:$HTTPS_PORT:$HOST" "${auth[@]}" \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -H 'MCP-Protocol-Version: 2025-06-18' \
    --data "$2" "https://mcp.$DOMAIN:$HTTPS_PORT/mcp" | sed -n 's/^data: //p; /^{/p'
}
# app_ok HOST: the sample app itself answers 200 (not the "Waking up"/"No app
# here" pages, which are HTML too).
app_ok() { # app_ok HOST [MARKER]
  local out
  out="$(curl -sk --max-time 15 --resolve "$1:$HTTPS_PORT:$HOST" -w '\n%{http_code}' "https://$1:$HTTPS_PORT/")"
  if [[ "$(tail -1 <<<"$out")" != 200 ]] || ! grep -q "${2:-$SAMPLE_MARKER}" <<<"$out"; then
    echo "HTTP $(tail -1 <<<"$out")"
    return 1
  fi
}
# jq_status FILTER: FILTER's value in an API answer, or "missing" when the app
# or deployment doesn't exist, so a wait stops at once (a create refused by a
# forge's timeout would otherwise wait the whole BUILD_WAIT for nothing).
jq_status() { jq -r "if .error == \"not found\" then \"missing\" else ($1) end"; }
app_status() { body_of "$(api GET "/v1/apps/$1" "$2")" | jq_status .status; }
wait_status() { # wait_status APP TOKEN STATUS -> prints the final status (the analysis clones the repo)
  local st=""
  for _ in $(seq 1 100); do st="$(app_status "$1" "$2")"; [[ "$st" == "$3" || "$st" == missing ]] && break; sleep 3; done
  echo "$st"
}
detection_of() { body_of "$(api GET "/v1/apps/$1" "$2")" | jq -c .detection; }
# BUILD_WAIT: seconds to wait for a deployment; the first build downloads large
# base images, which takes a while on slow connections.
BUILD_WAIT="${BUILD_WAIT:-1800}"
wait_deploy() { # wait_deploy APP TOKEN -> the latest deployment's status, once it ends
  local st=""
  for _ in $(seq 1 $(( BUILD_WAIT / 5 ))); do
    st="$(body_of "$(api GET "/v1/apps/$1/deployments" "$2")" | jq_status '.deployments[0].status')"
    case "$st" in running|failed|cancelled|done|missing) break ;; esac
    sleep 5
  done
  echo "$st"
}
wait_deployment() { wait_deploy "$APP" "$1"; } # wait_deployment TOKEN: of $APP
build_log() { # build_log APP TOKEN -> the latest deployment's log
  local dep
  dep="$(body_of "$(api GET "/v1/apps/$1/deployments" "$2")" | jq -r '.deployments[0].id')"
  body_of "$(api GET "/v1/apps/$1/deployments/$dep/log" "$2")" | jq -r .log
}
# dash_login JAR EMAIL PASSWORD [CURL-ARGS…] -> "<status> <redirect>" of a
# dashboard sign-in, cookies in JAR. Most parts sign in from one address,
# whose budget (10 a minute, one back every 6 s) earlier parts may have
# spent: a 429 is the limit working, not a failure of this part's, so it
# waits for the refill (up to ~70 s) and tries again.
dash_login() {
  local jar="$1" email="$2" pw="$3" r=""; shift 3
  for _ in $(seq 1 12); do
    r="$(curl -sk --max-time 30 "${RES[@]}" "$@" -b "$jar" -c "$jar" -H "Origin: $D" -o /dev/null -w '%{http_code} %{redirect_url}' \
      --data-urlencode "email=$email" --data-urlencode "password=$pw" "$D/login")"
    [[ "$r" == "429 "* ]] || break
    sleep 6
  done
  echo "$r"
}
# psql_cp SQL -> the platform database's answer (unaligned, tuples only)
psql_cp() { remote "cd /opt/fodycloud && docker compose exec -T postgres psql -U fodycloud -d fodycloud -tAc \"$1\""; }
mailpit_text() { # mailpit_text TO SUBJECT-PART -> text of the newest matching message
  local id
  for _ in $(seq 1 20); do
    id="$(remote "curl -s 'http://127.0.0.1:8025/api/v1/search?query=to:$1'" | jq -r --arg s "$2" '[.messages[]? | select(.Subject | contains($s))][0].ID // empty')"
    [[ -n "$id" ]] && { remote "curl -s http://127.0.0.1:8025/api/v1/message/$id" | jq -r .Text; return 0; }
    sleep 2
  done
  return 1
}
mail_has() { # mail_has TO SUBJECT-PART TEXT
  (( $# == 3 )) || { echo "mail_has: expected TO SUBJECT-PART TEXT, got $# arguments" >&2; return 2; }
  mailpit_text "$1" "$2" | grep -q "$3"
}

# --- The three-server cluster (cluster-test.sh, upgrade-test.sh): eu-1 is
# the control plane's server (remote), et-1 and cm-1 are nodes.
declare -A SERVER_IP=([eu-1]=203.0.113.10 [et-1]=203.0.113.11 [cm-1]=203.0.113.12)
# on NODE CMD…: runs a shell command on a node as root.
# shellcheck disable=SC2029
on() { local n="$1"; shift; ssh "${SSH_OPTS[@]}" "root@${SERVER_IP[$n]}" "$@"; }
on_server() { local n="$1"; shift; if [[ "$n" == eu-1 ]]; then remote "$@"; else on "$n" "$@"; fi; }
compose_on() { local n="$1"; shift; on "$n" "cd /opt/fodycloud && docker compose $*"; }
# answers_on IP HOST [MARKER]: the app answers from that server, reached as a
# visitor would: its name resolved by this PC through the delegation of
# apps.<domain> to the servers' DNS, and a certificate the test CA issued
# there (HTTP-01). A new name may take ~25 s to reach the DNS, and its
# certificate a little longer: up to a minute of retries ($TRIES × 3 s).
visit() { curl -s --max-time 15 --cacert "$CA_ROOT" -w '\n%{remote_ip} %{http_code}' "https://$1/"; }
answers_on() {
  local out
  for _ in $(seq 1 "${TRIES:-20}"); do
    out="$(visit "$2")"
    [[ "$(tail -1 <<<"$out")" == "$1 200" ]] && grep -q "${3:-$SAMPLE_MARKER}" <<<"$out" && return 0
    sleep 3
  done
  echo "server and HTTP status: $(tail -1 <<<"$out")"
  return 1
}
# dns_a SERVER NAME: the A record a server's apps DNS gives NAME.
dns_a() { host -W 3 -t A "$2" "$1" 2>/dev/null | awk '/has address/ {print $NF}'; }
# seen_nodes: the nodes whose agent reported in the last minute.
seen_nodes() { psql_cp "SELECT string_agg(name, ' ' ORDER BY name) FROM nodes WHERE NOT is_primary AND last_seen > now() - interval '1 minute'"; }
app_id() { psql_cp "SELECT id FROM apps WHERE name='$1'"; }
# seed SERVER APP TEXT: 5 MB of random files in the app's volume, and TEXT
# in its table notes.
seed() {
  local id; id="$(app_id "$2")"
  on_server "$1" "d=\$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-$2) && head -c 5000000 /dev/urandom > \"\$d/blob\" &&
    cd /opt/fodycloud && docker compose exec -T apps-postgres psql -q -U fcadmin -d app_$id -c \"SET ROLE app_$id; CREATE TABLE IF NOT EXISTS notes(t text); INSERT INTO notes VALUES ('$3')\""
}
# data_of SERVER APP: the checksum of the app's /data/blob and the rows of its
# table notes, read on that server: "<md5> <rows>".
data_of() {
  local id; id="$(app_id "$2")"
  on_server "$1" "d=\$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-$2 2>/dev/null) && md5sum < \"\$d/blob\" | cut -c1-32 | tr '\n' ' ';
    cd /opt/fodycloud && docker compose exec -T apps-postgres psql -U fcadmin -d app_$id -tAc 'SELECT string_agg(t, chr(44) ORDER BY t) FROM notes' 2>/dev/null"
}
# dash ARGS…: the dashboard as a signed-in browser, with the cookies in $DJAR.
DASH="https://dashboard.$DOMAIN"
dash() { curl -s --max-time 30 --cacert "$CA_ROOT" -b "$DJAR" -c "$DJAR" -H "Origin: $DASH" "$@"; }
container_of() { remote "docker ps --filter label=fodycloud.app=$APP --format '{{.Names}}' | head -1"; }
limits_of() { remote "docker inspect $(container_of) --format '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.PidsLimit}}'"; }
