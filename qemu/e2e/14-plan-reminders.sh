# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as TOK_A, JAR or
# RES come from e2e-test.sh and earlier parts (hence SC2153 is off here).

section "Plan reminders"
fc admin set-plan --email "$B_EMAIL" --plan student --until "$(date -u -d '+2 days' +%F)" --note e2e >/dev/null
fc admin expire >/dev/null
check "plan-expiry reminder emailed" mailpit_text "$B_EMAIL" "plan ends"
fc admin revoke-plan --email "$B_EMAIL" >/dev/null

section "Plan grants: partner codes and school domains"
GJAR="$(mktemp)" GADM="https://admin.$DOMAIN:$HTTPS_PORT" GARES=(--resolve "admin.$DOMAIN:$HTTPS_PORT:$HOST")
gadm() { curl -sk --max-time 30 "${GARES[@]}" -b "$GJAR" -c "$GJAR" -H "Origin: $GADM" "$@"; }
fc admin create-admin --email "e2e-grants@$DOMAIN" >/dev/null 2>&1 || true
gadm -o /dev/null --data-urlencode "email=e2e-grants@$DOMAIN" --data-urlencode "password=$PASSWORD" "$GADM/login"
GRANT_END="$(date -u -d '+200 days' +%F)"
CODE_PAGE="$(gadm --data kind=code --data plan=student --data "valid_until=$GRANT_END" --data max_uses=1 --data-urlencode "note=e2e code" "$GADM/grants")"
CODE="$(grep -oE '[A-HJ-NP-Z2-9]{4}(-[A-HJ-NP-Z2-9]{4}){3}' <<<"$CODE_PAGE" | head -1)"
check "admin creates a partner code in the panel (shown once)" bash -c '[[ -n "$1" ]] && grep -q "won.t be shown again" <<<"$2"' _ "$CODE" "$CODE_PAGE"
check "only the code's hash is stored" bash -c '[[ "$1" =~ ^[0-9a-f]{64}$ ]]' _ "$(psql_cp "SELECT value FROM plan_grants WHERE kind='code' AND note='e2e code'")"
check "...and the panel shows only its first characters" bash -c 'grep -q "${2:0:4}…" <<<"$1" && ! grep -q "$2" <<<"$1"' _ "$(gadm "$GADM/platform")" "$CODE"
check "the Account page offers to redeem a code on the free plan" bash -c 'grep -q "action=\"/account/redeem\"" <<<"$1"' _ \
  "$(curl -sk -b "$JAR" "${RES[@]}" "$D/account")"
check "a wrong code is refused" expect 422 "$(api POST /v1/me/redeem "$TOK_B" '{"code":"AAAA-BBBB-CCCC-DDDD"}')" "isn't valid"
check "a student redeems the code (lower case, no dashes)" expect 202 \
  "$(api POST /v1/me/redeem "$TOK_B" "{\"code\":\"$(tr '[:upper:]' '[:lower:]' <<<"${CODE//-/}")\"}")" '"plan":"student"'
check "...until the grant's date" bash -c '[[ "$1" == "$2"* ]]' _ "$(body_of "$(api GET /v1/me "$TOK_B")" | jq -r .plan.valid_until)" "$GRANT_END"
check "...and is told by email" mailpit_text "$B_EMAIL" "You have the FodyCloud student plan"
check "...recorded in the plan audit, by no admin" bash -c 'grep -q "partner code" <<<"$1"' _ "$(psql_cp "SELECT note FROM plan_changes WHERE changed_by IS NULL AND note LIKE 'partner code%' ORDER BY id DESC LIMIT 1")"
# Another student, on free.
U_EMAIL="grant-user-$RANDOM@$DOMAIN"
fc admin create-user --email "$U_EMAIL" >/dev/null
U_TOK="$(fc admin create-token --email "$U_EMAIL" --name e2e-grants)"
check "a used-up code is refused" expect 422 "$(api POST /v1/me/redeem "$U_TOK" "{\"code\":\"$CODE\"}")" "used up"
fc admin revoke-plan --email "$B_EMAIL" >/dev/null

SCHOOL="school.$DOMAIN" G_EMAIL="grant-$RANDOM$RANDOM@cs.school.$DOMAIN" G2JAR="$(mktemp)"
check "admin creates a school domain grant" bash -c 'grep -q "Grant+created" <<<"$1"' _ \
  "$(gadm -o /dev/null -D - --data kind=domain --data-urlencode "domain=$SCHOOL" --data plan=student --data "valid_until=$GRANT_END" "$GADM/grants")"
curl -sk --max-time 30 "${RES[@]}" -b "$G2JAR" -c "$G2JAR" -H "Origin: $D" -o /dev/null --data-urlencode "email=$G_EMAIL" \
  --data-urlencode "password=$PASSWORD" --data accept_terms=1 "$D/signup"
check "before confirming the address, the account is on free" test -z "$(psql_cp "SELECT plan FROM subscriptions s JOIN users u ON u.id=s.user_id WHERE u.email='$G_EMAIL'")"
GLINK="$(mailpit_text "$G_EMAIL" "Confirm" | grep -oE "https://dashboard\.$DOMAIN/[a-z]+\?token=[A-Za-z0-9_-]+" | head -1 | sed "s#dashboard\.$DOMAIN/#dashboard.$DOMAIN:$HTTPS_PORT/#")"
curl -sk --max-time 30 "${RES[@]}" -b "$G2JAR" -c "$G2JAR" -o /dev/null "$GLINK"
check "confirming an address at a subdomain of the school gives its plan" test "$(psql_cp "SELECT plan FROM subscriptions s JOIN users u ON u.id=s.user_id WHERE u.email='$G_EMAIL'")" = student
check "...and the student is told by email" mailpit_text "$G_EMAIL" "You have the FodyCloud student plan"
GID="$(psql_cp "SELECT id FROM plan_grants WHERE value='$SCHOOL' AND disabled_at IS NULL")"
check "admin disables the grant" bash -c 'grep -q "Grant+disabled" <<<"$1"' _ "$(gadm -o /dev/null -D - -X POST "$GADM/grants/$GID/disable")"
check "the student keeps the plan it gave" test "$(psql_cp "SELECT plan FROM subscriptions s JOIN users u ON u.id=s.user_id WHERE u.email='$G_EMAIL'")" = student
G_TOK="$(gadm --data-urlencode name=e2e-grants "$GADM/tokens" | grep -oE 'fca_[A-Za-z0-9_-]{20,}' | head -1)"
check "the grants are on the admin API" bash -c 'jq -e "[.grants[] | select(.domain == \"$2\" and .disabled_at != null)] | length == 1" <<<"$1" >/dev/null' _ \
  "$(body_of "$(api GET /v1/admin/grants "$G_TOK")")" "$SCHOOL"
gadm -o /dev/null -X POST "$GADM/logout"
fc admin remove-admin --email "e2e-grants@$DOMAIN" >/dev/null # 18-account-and-domains.sh expects admin@ to be the last admin
rm -f "$GJAR" "$G2JAR"
