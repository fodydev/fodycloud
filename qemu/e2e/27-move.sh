# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as TOK_A, JAR or
# RES come from e2e-test.sh and earlier parts (hence SC2153 is off here).
# Moving apps between regions: what a student is refused. The moves
# themselves run between servers, in cluster-test.sh.

section "Moving an app to another region (refusals)"
MY_REGION="$(body_of "$(api GET "/v1/apps/$APP" "$TOK_A")" | jq -r .region)"
check "moving to the app's own region is refused" expect 422 \
  "$(api POST "/v1/apps/$APP/move" "$TOK_A" "{\"region\":\"$MY_REGION\",\"confirm\":\"$APP\"}")" "already in this region\|no other region"
check "...a move needs the app's name as confirmation" expect 422 \
  "$(api POST "/v1/apps/$APP/move" "$TOK_A" '{"region":"elsewhere","confirm":"nope"}')" "confirmation does not match\|no other region"
TOK_MRO="$(fc admin create-token --email "$A_EMAIL" --name e2e-move-readonly --scopes apps:read)"
check "...a read-only token can't move an app" expect 403 "$(api POST "/v1/apps/$APP/move" "$TOK_MRO" "{\"region\":\"$MY_REGION\",\"confirm\":\"$APP\"}")"
check "...nor another student" expect 404 "$(api POST "/v1/apps/$APP/move" "$TOK_B" "{\"region\":\"$MY_REGION\",\"confirm\":\"$APP\"}")"
check "MCP offers move_app, marked destructive" bash -c 'jq -e ".result.tools[] | select(.name==\"move_app\") | .annotations.destructiveHint == true" <<<"$1" >/dev/null' _ \
  "$(mcp "$TOK_A" '{"jsonrpc":"2.0","id":40,"method":"tools/list"}')"
check "...and refuses a move without confirmation" bash -c 'jq -e ".result.isError == true" <<<"$1" >/dev/null' _ \
  "$(mcp "$TOK_A" "{\"jsonrpc\":\"2.0\",\"id\":41,\"method\":\"tools/call\",\"params\":{\"name\":\"move_app\",\"arguments\":{\"app\":\"$APP\",\"region\":\"$MY_REGION\",\"confirm\":\"\"}}}")"
MJAR="$(mktemp)"
MLOGIN="$(curl -sk "${RES[@]}" -c "$MJAR" -H "Origin: $D" -o /dev/null -w '%{http_code} %{redirect_url}' --data-urlencode "email=$A_EMAIL" --data-urlencode "password=$PASSWORD" "$D/login")"
OPEN_REGIONS="$(body_of "$(api GET /v1/regions "$TOK_A")" | jq '[.regions[] | select(.status=="open")] | length')"
if [[ "$OPEN_REGIONS" == 1 ]]; then
  check "one region: the app's page has no Region card" bash -c '! grep -q "id=\"region\"" <<<"$1" && grep -q "Delete app" <<<"$1"' _ "$(curl -sk -b "$MJAR" "${RES[@]}" "$D/apps/$APP/advanced")"
else
  check "several regions: the app's page offers the others" bash -c 'grep -q "id=\"region\"" <<<"$1" && ! grep -q "<option value=\"$2\">" <<<"$(sed -n "/id=\"region\"/,/<\/section>/p" <<<"$1")" ||
    { echo "sign-in: $3, region $2, $4 open regions; page: $(grep -o "<title>[^<]*" <<<"$1"), $(grep -c "<section" <<<"$1") cards"; exit 1; }' _ \
    "$(curl -sk -b "$MJAR" "${RES[@]}" "$D/apps/$APP/advanced")" "$MY_REGION" "$MLOGIN" "$OPEN_REGIONS"
fi
rm -f "$MJAR"
