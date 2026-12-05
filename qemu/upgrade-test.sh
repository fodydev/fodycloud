#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# A platform that grows: installed on eu-1 alone, with a student's app, its
# files and database, then given et-1 and cm-1 as docs/operations/
# regions-and-servers.md tells operators to (add `nodes`, apply). The app
# must keep running with its data, the new servers must join, and a student
# who accepted the previous policies is told about the new ones. ~25 minutes,
# both applies included.
#
#   qemu/run-cluster.sh && qemu/upgrade-test.sh && qemu/cluster-test.sh
#
# Run it on fresh VMs: it provisions eu-1 alone first (replacing what an
# earlier apply provisioned).
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
# shellcheck source=qemu/testlib.sh
source "$HERE/testlib.sh"
PASSWORD="upgrade-password-123"
# shellcheck source=qemu/e2e/lib.sh
source "$HERE/e2e/lib.sh"
command -v jq >/dev/null || { echo "jq is required"; exit 1; }
command -v host >/dev/null || { echo "host (bind9-host) is required"; exit 1; }
[[ "$NET" == bridge ]] || { echo "The cluster needs the bridge network (sudo qemu/net-setup.sh)." >&2; exit 1; }

# The region eu-1 had from the start (test-cluster.tfvars): an operator who
# installed without one keeps region "main" and only sets its label.
REGION='{name="eu",label="Europe",node="eu-1"}'
tf() { tofu -chdir="$ROOT/terraform" "$@"; }
psql_cp() { remote "cd /opt/fodycloud && docker compose exec -T postgres psql -U fodycloud -d fodycloud -tAc \"$1\""; }
visit() { curl -s --max-time 15 --cacert "$CA_ROOT" -w '\n%{remote_ip} %{http_code}' "https://$1/"; }
answers_on() { # answers_on IP HOST MARKER: through the PC's resolver (delegated apps.<domain>)
  local out
  for _ in $(seq 1 20); do
    out="$(visit "$2")"
    [[ "$(tail -1 <<<"$out")" == "$1 200" ]] && grep -q "$3" <<<"$out" && return 0
    sleep 3
  done
  echo "server and HTTP status: $(tail -1 <<<"$out")"
  return 1
}
wait_deploy() {
  local st=""
  for _ in $(seq 1 $(( BUILD_WAIT / 5 ))); do
    st="$(body_of "$(api GET "/v1/apps/$1/deployments" "$2")" | jq -r '.deployments[0].status')"
    case "$st" in running|failed|cancelled|done) break ;; esac
    sleep 5
  done
  echo "$st"
}
app_id() { psql_cp "SELECT id FROM apps WHERE name='$1'"; }
data_of() { # data_of APP: "<md5 of /data/blob> <rows of notes>" on eu-1
  local id; id="$(app_id "$1")"
  remote "d=\$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-$1 2>/dev/null) && md5sum < \"\$d/blob\" | cut -c1-32 | tr '\n' ' ';
    cd /opt/fodycloud && docker compose exec -T apps-postgres psql -U fcadmin -d app_$id -tAc 'SELECT string_agg(t, chr(44) ORDER BY t) FROM notes' 2>/dev/null"
}

section "Upgrade: eu-1 alone (no nodes)"
R=() # a fresh VM at the same address: provision it again
grep -qxF terraform_data.provision <<<"$(tf state list 2>/dev/null)" && R+=(-replace=terraform_data.provision)
check "apply with one server" tf apply -auto-approve -no-color "${R[@]}" \
  -var-file=../qemu/test.tfvars -var "region=$REGION"
check "the platform has one server, eu-1" test "$(psql_cp "SELECT string_agg(name, ' ') FROM nodes")" = eu-1

U_EMAIL="upgrade@$DOMAIN"
fc admin create-user --email "$U_EMAIL" >/dev/null 2>&1 || true
fc admin set-plan --email "$U_EMAIL" --plan student --note upgrade >/dev/null
TOK_U="$(fc admin create-token --email "$U_EMAIL" --name upgrade --scopes apps:read,apps:write)"
check "a static site on eu-1 -> 202" expect 202 "$(api POST /v1/apps "$TOK_U" \
  '{"name":"u-site","repo_url":"https://github.com/octocat/Spoon-Knife","branch":"main","stack":{"language":"static","framework":"static"}}')"
api POST /v1/apps/u-site/services/volume "$TOK_U" >/dev/null
api POST /v1/apps/u-site/services/postgres "$TOK_U" >/dev/null
check "...running, with a volume and a database" test "$(wait_deploy u-site "$TOK_U")" = running
ID="$(app_id u-site)"
remote "d=\$(docker volume inspect -f '{{.Mountpoint}}' fc-vol-u-site) && head -c 1000000 /dev/urandom > \"\$d/blob\" &&
  cd /opt/fodycloud && docker compose exec -T apps-postgres psql -q -U fcadmin -d app_$ID -c \"SET ROLE app_$ID; CREATE TABLE notes(t text); INSERT INTO notes VALUES ('before-nodes')\""
BEFORE="$(data_of u-site)"
check "...holding files and a table" bash -c '[[ "$1" =~ ^[0-9a-f]{32}\ before-nodes$ ]] || { echo "$1"; exit 1; }' _ "$BEFORE"
check "...answering from eu-1" answers_on 203.0.113.10 "u-site.apps.$DOMAIN" "Fork me"
# The student accepted the previous policies, as on a platform that ran the
# previous release: the next start announces the new ones.
psql_cp "UPDATE users SET terms_version='2026-11-26' WHERE email='$U_EMAIL'; DELETE FROM legal_announcements" >/dev/null

section "Upgrade: add et-1 and cm-1 (docs/operations/regions-and-servers.md)"
check "apply with nodes" tf apply -auto-approve -no-color \
  -var-file=../qemu/test.tfvars -var-file=../qemu/test-cluster.tfvars
seen_nodes() { psql_cp "SELECT string_agg(name, ' ' ORDER BY name) FROM nodes WHERE NOT is_primary AND last_seen > now() - interval '1 minute'"; }
for _ in $(seq 1 45); do [[ "$(seen_nodes)" == "cm-1 et-1" ]] && break; sleep 2; done
check "both new servers report to the control plane" test "$(seen_nodes)" = "cm-1 et-1"
check "the existing app stays on eu-1" test "$(psql_cp "SELECT node FROM apps WHERE name='u-site'")" = eu-1
check "...keeps its files and its table" test "$(data_of u-site)" = "$BEFORE"
check "...and answers from eu-1, through every server's DNS" answers_on 203.0.113.10 "u-site.apps.$DOMAIN" "Fork me"
for ip in 203.0.113.11 203.0.113.12; do
  check "...$ip answers its name with eu-1's address" bash -c \
    '[[ "$(host -W 3 -t A "u-site.apps.$1" "$2" | awk "/has address/ {print \$NF}")" == 203.0.113.10 ]]' _ "$DOMAIN" "$ip"
done
check "students can now choose et and cm" bash -c '[[ "$1" == "cm et eu" ]] || { echo "$1"; exit 1; }' _ \
  "$(body_of "$(api GET /v1/regions "$TOK_U")" | jq -r '[.regions[].name] | sort | join(" ")')"

section "Upgrade: a change to the servers' list alone applies"
# Only config/nodes.json changes (no new image, no compose change): the
# control plane reads it at startup, so the apply must restart it.
label_of() { body_of "$(api GET /v1/regions "$TOK_U")" | jq -r --arg r "$1" '.regions[] | select(.name == $r) | .label'; }
RELABEL="$(mktemp --suffix=.tfvars)"
sed 's/region_label = "Cameroon"/region_label = "Cameroon (Douala)"/' "$HERE/test-cluster.tfvars" >"$RELABEL"
check "the test renames a region (positive control)" grep -q 'Cameroon (Douala)' "$RELABEL"
check "apply with cm's label changed" tf apply -auto-approve -no-color -var-file=../qemu/test.tfvars -var-file="$RELABEL"
check "...students see the new label" test "$(label_of cm)" = "Cameroon (Douala)"
check "apply with the label back" tf apply -auto-approve -no-color -var-file=../qemu/test.tfvars -var-file=../qemu/test-cluster.tfvars
check "...students see it again" test "$(label_of cm)" = Cameroon
rm -f "$RELABEL"

section "Upgrade: the new policies are announced"
announced() { psql_cp "SELECT effective_at - announced_at >= interval '29 days' FROM legal_announcements"; }
for _ in $(seq 1 30); do [[ "$(announced)" == t ]] && break; sleep 5; done
check "the policies are announced 30 days ahead (within 2.5 min)" test "$(announced)" = t
DATE="$(psql_cp "SELECT to_char(effective_at AT TIME ZONE 'UTC', 'FMDD FMMonth YYYY') FROM legal_announcements")"
policy_mail() {
  remote "curl -s 'http://127.0.0.1:8025/api/v1/search?query=to:$U_EMAIL'" |
    jq -e --arg d "$DATE" '[.messages[]? | select(.Subject == ("FodyCloud'"'"'s terms and privacy policy change on " + $d))] | length == 1' >/dev/null
}
for _ in $(seq 1 24); do policy_mail && break; sleep 5; done
check "the student gets one email: \"…change on $DATE\"" policy_mail
check "/legal/terms shows that date" bash -c 'grep -q "Effective date:</strong> $2" <<<"$1"' _ \
  "$(curl -s --cacert "$CA_ROOT" "https://$DOMAIN/legal/terms")" "$DATE"
DJAR="$(mktemp)"; DASH="https://dashboard.$DOMAIN"
dash() { curl -s --max-time 30 --cacert "$CA_ROOT" -b "$DJAR" -c "$DJAR" -H "Origin: $DASH" "$@"; }
dash -o /dev/null --data-urlencode "email=$U_EMAIL" --data-urlencode "password=$PASSWORD" "$DASH/login"
check "the dashboard shows the banner with the date" bash -c 'grep -q "data-policy" <<<"$1" && grep -q "change on <strong>$2</strong>" <<<"$1"' _ \
  "$(dash "$DASH/apps")" "$DATE"
check "the API keeps working meanwhile" expect 200 "$(api GET /v1/apps "$TOK_U")" u-site
dash -o /dev/null -X POST "$DASH/policies/ack"
check "Got it hides the banner" bash -c '! grep -q "data-policy" <<<"$1" && grep -q "u-site" <<<"$1"' _ "$(dash "$DASH/apps")"
check "...and records the new version" test "$(psql_cp "SELECT terms_version FROM users WHERE email='$U_EMAIL'")" = \
  "$(psql_cp "SELECT version FROM legal_announcements")"
rm -f "$DJAR"

# The next suites start from a platform whose policies are in effect, so
# accounts they create see no banner and get no notice.
psql_cp "UPDATE legal_announcements SET effective_at = announced_at" >/dev/null
api DELETE "/v1/apps/u-site?confirm=u-site" "$TOK_U" >/dev/null
finish
