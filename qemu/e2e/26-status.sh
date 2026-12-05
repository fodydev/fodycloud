# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as TOK_A, JAR or
# RES come from e2e-test.sh and earlier parts (hence SC2153 is off here).
# After the backups part: the backup it ran is on the status page.

section "Status page, health reports and incidents"
S="https://status.$DOMAIN:$HTTPS_PORT"; SRES=(--resolve "status.$DOMAIN:$HTTPS_PORT:$HOST")
NODE="$(remote "grep ^NODE_NAME= /opt/fodycloud/.env | cut -d= -f2")"
pub_status() { curl -sk --max-time 15 --resolve "api.$DOMAIN:$HTTPS_PORT:$HOST" "https://api.$DOMAIN:$HTTPS_PORT/v1/status"; }
# wait_pub_status JQ-FILTER: until the public status matches (snapshots every 30 s,
# health reports every minute).
wait_pub_status() {
  local out
  for _ in $(seq 1 30); do
    out="$(pub_status)"
    jq -e "$1" <<<"$out" >/dev/null 2>&1 && return 0
    sleep 5
  done
  echo "$out" | jq -c '{status, regions: [.regions[]? | {name, status, components: [.components[] | {id, status, detail}]}], incidents: [.incidents[]? | {title, status}]}'
  return 1
}
check "GET /v1/status needs no token, a card per region and the platform" wait_pub_status \
  '(.regions | length) >= 1 and ([.platform[].id] | index("web")) != null'
# One server, or the cluster's control plane when cluster-test.sh ran before.
N_STATUS="$(pub_status | jq '.regions | length')"
check "...its hosting is operational, with 90 days of history" wait_pub_status \
  '.regions[0].components[] | select(.id=="hosting") | .status == "operational" and (.history | length) == 90'
check "...the backup the previous part ran counts (health report)" wait_pub_status \
  '.regions[0].components[] | select(.id=="backups") | .status == "operational"'
PAGE="$(curl -sk --max-time 15 "${SRES[@]}" -D - "$S/")"
check "status.<domain> serves the page, cached 30 s, no script" bash -c \
  'grep -qi "^cache-control: public, max-age=30" <<<"$1" && grep -q "FodyCloud status" <<<"$1" && ! grep -q "<script" <<<"$1"' _ "$PAGE"
check "...its own strict CSP" bash -c 'grep -qi "^content-security-policy: default-src '"'"'none'"'"'; style-src '"'"'self'"'"'" <<<"$1"' _ "$PAGE"
if [[ "$N_STATUS" == 1 ]]; then
  check "...one card, no region headings on a single server" bash -c 'grep -q "App hosting" <<<"$1" && ! grep -q "<h2>Platform" <<<"$1"' _ "$PAGE"
else
  check "...a heading per region ($N_STATUS), then the platform" bash -c 'grep -q "App hosting" <<<"$1" && grep -q "<h2>Platform" <<<"$1"' _ "$PAGE"
fi
check "...status.json, the same data" bash -c "curl -sk ${SRES[*]} $S/status.json | jq -e '.regions | length == $N_STATUS' >/dev/null"
check "this server's copy host serves the live page" bash -c \
  "curl -sk --max-time 15 --resolve $NODE.status.apps.$DOMAIN:$HTTPS_PORT:$HOST https://$NODE.status.apps.$DOMAIN:$HTTPS_PORT/ | grep -q 'App hosting'"
check "every page's footer links to the status page" bash -c \
  "curl -sk ${HOME_RES[*]} https://$DOMAIN:$HTTPS_PORT/ | grep -q 'href=\"https://status.$DOMAIN/\">Status</a>'"

# Admins: the diagnostics.
DIAG="$(body_of "$(api GET /v1/admin/status "$TOK_ADMIN")")"
check "the admin diagnostics list this server's health report" bash -c \
  'jq -e ".servers[0].primary and .servers[0].health.disk_percent > 0 and .servers[0].health.backup_ok != null and (.servers[0].problems | type) == \"array\"" <<<"$1" >/dev/null || { echo "$1" | head -c 2000; exit 1; }' _ "$DIAG"
check "...with the apps' DNS and PostgreSQL answering" bash -c 'jq -e ".servers[0].health.dns == true and .servers[0].health.apps_db == true" <<<"$1" >/dev/null' _ "$DIAG"
check "a student token can't read them" expect 403 "$(api GET /v1/admin/status "$TOK_A")" "admins only"

# Incidents: posted by admins, on the page and in the affected students' dashboard.
REGION="$(body_of "$(api GET "/v1/apps/$APP" "$TOK_A")" | jq -r .region)"
NJAR="$(mktemp)"
check "student A signs in again (earlier parts ended the session)" bash -c '[[ "$1" == "303 "*/apps ]]' _ \
  "$(curl -sk "${RES[@]}" -c "$NJAR" -H "Origin: $D" -o /dev/null -w '%{http_code} %{redirect_url}' --data-urlencode "email=$A_EMAIL" --data-urlencode "password=$PASSWORD" "$D/login")"
check "an incident needs a valid impact" expect 422 "$(api POST /v1/admin/incidents "$TOK_ADMIN" '{"kind":"incident","title":"x","impact":"bad","body":"x"}')"
INC="$(api POST /v1/admin/incidents "$TOK_ADMIN" "{\"kind\":\"incident\",\"title\":\"E2E slow builds\",\"impact\":\"degraded\",\"regions\":[\"$REGION\"],\"body\":\"We are looking into it.\"}")"
check "admin posts an incident for the region" expect 202 "$INC" '"id"'
INC_ID="$(body_of "$INC" | jq -r .id)"
check "...it is on the status page at once, the region degraded" bash -c \
  "curl -sk ${SRES[*]} $S/ | grep -q 'E2E slow builds' && curl -sk ${SRES[*]} $S/status.json | jq -e '.regions[] | select(.name==\"$REGION\") | .status == \"degraded\"' >/dev/null"
check "...student A (an app in the region) sees the banner" bash -c \
  "curl -sk -b $NJAR ${RES[*]} $D/apps | grep -q 'Ongoing incident.*E2E slow builds'"
check "...MCP platform_status reports it" bash -c 'jq -e "[.incidents[].title] | index(\"E2E slow builds\") != null" <<<"$1" >/dev/null' _ \
  "$(mcp "$TOK_A" '{"jsonrpc":"2.0","id":30,"method":"tools/call","params":{"name":"platform_status","arguments":{}}}' | jq -r '.result.content[0].text')"
check "admin resolves it" expect 202 "$(api POST "/v1/admin/incidents/$INC_ID/updates" "$TOK_ADMIN" '{"status":"resolved","body":"Fixed."}')"
check "...the banner is gone, the incident is in the past ones" bash -c \
  "! curl -sk -b $NJAR ${RES[*]} $D/apps | grep -q 'E2E slow builds' && curl -sk ${SRES[*]} $S/ | grep -q 'Past incidents'"
check "a resolved incident can't be updated" expect 422 "$(api POST "/v1/admin/incidents/$INC_ID/updates" "$TOK_ADMIN" '{"status":"monitoring","body":"x"}')"

# Maintenance: shown to students a day before it starts.
START="$(date -u -d '+2 hours' +%Y-%m-%dT%H:%M:00Z)" END="$(date -u -d '+3 hours' +%Y-%m-%dT%H:%M:00Z)"
check "a maintenance needs its times" expect 422 "$(api POST /v1/admin/incidents "$TOK_ADMIN" '{"kind":"maintenance","title":"x","body":"x"}')" "start and a later end"
MNT="$(api POST /v1/admin/incidents "$TOK_ADMIN" "{\"kind\":\"maintenance\",\"title\":\"E2E database upgrade\",\"body\":\"Short interruptions.\",\"starts_at\":\"$START\",\"ends_at\":\"$END\"}")"
check "admin plans a maintenance for the whole platform" expect 202 "$MNT"
check "...students see it in advance" bash -c "curl -sk -b $NJAR ${RES[*]} $D/apps | grep -q 'Planned maintenance.*E2E database upgrade'"
check "...it changes no status before it starts" wait_pub_status '.status != "maintenance"'
check "admin completes it" expect 202 "$(api POST "/v1/admin/incidents/$(body_of "$MNT" | jq -r .id)/updates" "$TOK_ADMIN" '{"status":"completed","body":"Done."}')"
fc admin create-admin --email "e2e-status@$DOMAIN" >/dev/null 2>&1 || true
SJAR="$(mktemp)"
curl -sk "${ARES[@]}" -b "$SJAR" -c "$SJAR" -H "Origin: $ADM" -o /dev/null \
  --data-urlencode "email=e2e-status@$DOMAIN" --data-urlencode "password=$PASSWORD" "$ADM/login"
check "the admin panel's Status page lists the server and the incidents" bash -c \
  'grep -q "<h2>Servers</h2>" <<<"$1" && grep -q "E2E database upgrade" <<<"$1"' _ "$(curl -sk "${ARES[@]}" -b "$SJAR" "$ADM/status")"
rm -f "$SJAR"
fc admin remove-admin --email "e2e-status@$DOMAIN" >/dev/null
rm -f "$NJAR"
