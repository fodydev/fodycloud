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
seed eu-1 u-site before-nodes
BEFORE="$(data_of eu-1 u-site)"
check "...holding files and a table" bash -c '[[ "$1" =~ ^[0-9a-f]{32}\ before-nodes$ ]] || { echo "$1"; exit 1; }' _ "$BEFORE"
check "...answering from eu-1" answers_on 203.0.113.10 "u-site.apps.$DOMAIN" "Fork me"
# The student accepted the previous policies, as on a platform that ran the
# previous release: the next start announces the new ones.
psql_cp "UPDATE users SET terms_version='2026-12-05' WHERE email='$U_EMAIL'; DELETE FROM legal_announcements" >/dev/null

section "Upgrade: add et-1 and cm-1 (docs/operations/regions-and-servers.md)"
check "apply with nodes" tf apply -auto-approve -no-color \
  -var-file=../qemu/test.tfvars -var-file=../qemu/test-cluster.tfvars
for _ in $(seq 1 45); do [[ "$(seen_nodes)" == "cm-1 et-1" ]] && break; sleep 2; done
check "both new servers report to the control plane" test "$(seen_nodes)" = "cm-1 et-1"
check "the existing app stays on eu-1" test "$(psql_cp "SELECT node FROM apps WHERE name='u-site'")" = eu-1
check "...keeps its files and its table" test "$(data_of eu-1 u-site)" = "$BEFORE"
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
# The banner, Got it and the legal pages: e2e/28-policies.sh.

# The next suites start from a platform whose policies are in effect, so
# accounts they create see no banner and get no notice.
psql_cp "UPDATE legal_announcements SET effective_at = announced_at" >/dev/null
api DELETE "/v1/apps/u-site?confirm=u-site" "$TOK_U" >/dev/null
finish "${SERVER_IP[@]}"
