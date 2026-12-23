# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as TOK_A, JAR or
# RES come from e2e-test.sh and earlier parts (hence SC2153 is off here).

# The dashboard in headless Chromium (e2e/browser/dashboard.mjs), run on this
# PC in Playwright's image (Apache-2.0), which needs Docker or Podman. Each of
# its lines becomes a check.
PLAYWRIGHT_VERSION=1.66.1
section "Dashboard in a browser (Playwright $PLAYWRIGHT_VERSION, Chromium)"
# The bans part stopped the app (reinstating a student doesn't restart its
# apps), and a stopped app's runtime log isn't polled: start it again.
app_status() { body_of "$(api GET "/v1/apps/$APP" "$TOK_A")" | jq -r .status; }
wait_deploy "$APP" "$TOK_A" >/dev/null
[[ "$(app_status)" == stopped ]] && api POST "/v1/apps/$APP/start" "$TOK_A" >/dev/null
for _ in $(seq 1 30); do [[ "$(app_status)" == running ]] && break; sleep 2; done
check "the app is running before the browser checks" test "$(app_status)" = running
# Chromium's resolver: every name goes to the server under test, except the
# other servers' latency probes (with nodes), which the dashboard times on
# those servers themselves.
RESOLVE=""
while IFS='|' read -r n ip; do
  [[ -n "$n" && -n "$ip" ]] && RESOLVE+="MAP $n.ping.apps.$DOMAIN $ip, "
done <<<"$(psql_cp "SELECT name, public_ip FROM nodes WHERE NOT is_primary ORDER BY name")"
RESOLVE+="MAP * $HOST"
BROWSER_OUT="$(docker run --rm --network host --ipc host --init \
  -v "$HERE/e2e/browser:/tests:ro" -w /tmp \
  -e FC_URL="https://dashboard.$DOMAIN:$HTTPS_PORT" -e FC_RESOLVE="$RESOLVE" \
  -e FC_EMAIL="$A_EMAIL" -e FC_PASSWORD="$PASSWORD" -e FC_APP="$APP" \
  "mcr.microsoft.com/playwright:v$PLAYWRIGHT_VERSION-noble" \
  sh -c "npm init -y >/dev/null && npm install --no-audit --no-fund --silent playwright@$PLAYWRIGHT_VERSION >/dev/null && cp /tests/dashboard.mjs . && node dashboard.mjs" 2>&1)"
check "the browser checks ran" grep -q '^PASS sign in' <<<"$BROWSER_OUT"
while IFS= read -r line; do
  case "$line" in
    "PASS "*) check "${line#PASS }" true ;;
    "FAIL "*) check "${line#FAIL }" false ;;
  esac
done <<<"$BROWSER_OUT"
grep -q '^\(PASS\|FAIL\) ' <<<"$BROWSER_OUT" || echo "$BROWSER_OUT" | tail -20
