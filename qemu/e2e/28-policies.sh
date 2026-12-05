# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as D, RES or
# HOME_RES come from earlier parts (hence SC2153 is off here).

section "Policies: announcing a new version to students"
# A platform that ran the previous release: a student accepted the previous
# policies, and the new version isn't announced yet (DELETE). The control
# plane announces it within a minute, 30 days ahead.
P_EMAIL="policies-$RANDOM@$DOMAIN" PJAR="$(mktemp)"
fc admin create-user --email "$P_EMAIL" >/dev/null
TOK_P="$(fc admin create-token --email "$P_EMAIL" --name policies --scopes apps:read)"
# From its own client address on the bridge: the suite's main one may have
# used up its sign-ins of the minute (10 per address).
P_VIA=(); [[ "$NET" == bridge ]] && P_VIA=(--interface 203.0.113.2)
pdash() { curl -sk --max-time 30 "${P_VIA[@]}" "${RES[@]}" -b "$PJAR" -c "$PJAR" -H "Origin: $D" "$@"; }
pg() { remote "cd /opt/fodycloud && docker compose exec -T postgres psql -U fodycloud -d fodycloud -tAc \"$1\""; }
p_login() {
  local r
  for _ in $(seq 1 12); do # with NET=user, wait for the limit to refill
    r="$(pdash -o /dev/null -w '%{http_code} %{redirect_url}' --data-urlencode "email=$P_EMAIL" --data-urlencode "password=$PASSWORD" "$D/login")"
    [[ "$r" == "429 "* ]] || break
    sleep 6
  done
  [[ "$r" == "303 "*"/apps" ]] || { echo "sign-in: $r"; return 1; }
}
check "the student signs in to the dashboard" p_login
check "policies in effect: no banner" bash -c '! grep -q "data-policy" <<<"$1" && grep -q "Apps" <<<"$1"' _ "$(pdash "$D/apps")"
pg "UPDATE users SET terms_version='2026-11-26' WHERE email='$P_EMAIL'; DELETE FROM legal_announcements" >/dev/null
announced() { pg "SELECT effective_at - announced_at >= interval '29 days' FROM legal_announcements"; }
for _ in $(seq 1 30); do [[ "$(announced)" == t ]] && break; sleep 5; done
check "the new version is announced 30 days ahead (within 2.5 min)" test "$(announced)" = t
P_DATE="$(pg "SELECT to_char(effective_at AT TIME ZONE 'UTC', 'FMDD FMMonth YYYY') FROM legal_announcements")"
check "the dashboard shows the banner with the date" bash -c 'grep -q "data-policy" <<<"$1" && grep -q "change on <strong>$2</strong>" <<<"$1"' _ \
  "$(pdash "$D/apps")" "$P_DATE"
policy_mails() {
  remote "curl -s 'http://127.0.0.1:8025/api/v1/search?query=to:$P_EMAIL'" |
    jq --arg d "$P_DATE" '[.messages[]? | select(.Subject == ("FodyCloud'"'"'s terms and privacy policy change on " + $d))] | length'
}
for _ in $(seq 1 24); do [[ "$(policy_mails)" == 1 ]] && break; sleep 5; done
check "the student gets the email once" test "$(policy_mails)" = 1
check "the API keeps working meanwhile" expect 200 "$(api GET /v1/apps "$TOK_P")"
legal() { curl -sk "${HOME_RES[@]}" "https://$DOMAIN:$HTTPS_PORT/legal/$1"; }
check "/legal/terms shows the date it applies from" bash -c 'grep -q "Effective date:</strong> $2" <<<"$1"' _ "$(legal terms)" "$P_DATE"
check "/legal/changes lists the changes, effective that date" bash -c 'grep -q "What changed in our policies" <<<"$1" && grep -q "effective $2" <<<"$1"' _ \
  "$(legal changes)" "$P_DATE"
check "the previous terms stay readable (26 November 2026)" bash -c 'grep -q "Effective date:</strong> 26 November 2026" <<<"$1" && grep -q "Operator" <<<"$1"' _ \
  "$(legal terms-2026-11-26)"
check "Got it hides the banner" bash -c '[[ "$1" == 303 ]] && ! grep -q "data-policy" <<<"$2"' _ \
  "$(pdash -o /dev/null -w '%{http_code}' -X POST "$D/policies/ack")" "$(pdash "$D/apps")"
check "...and records the new version" test "$(pg "SELECT terms_version FROM users WHERE email='$P_EMAIL'")" = \
  "$(pg "SELECT version FROM legal_announcements")"
check "a cross-site Got it is refused (403)" bash -c '[[ "$1" == 403 ]]' _ \
  "$(curl -sk --max-time 30 "${P_VIA[@]}" "${RES[@]}" -b "$PJAR" -H "Origin: https://evil.example" -o /dev/null -w '%{http_code}' -X POST "$D/policies/ack")"
# Students who sign up now accept the new version: no banner.
N_EMAIL="policies-new-$RANDOM@$DOMAIN" NJAR="$(mktemp)"
curl -sk --max-time 30 "${RES[@]}" -b "$NJAR" -c "$NJAR" -H "Origin: $D" -o /dev/null \
  --data-urlencode "email=$N_EMAIL" --data-urlencode "password=$PASSWORD" --data accept_terms=1 "$D/signup"
check "a new student sees no banner during the notice" bash -c '! grep -q "data-policy" <<<"$1" && grep -q "Confirm your email" <<<"$1"' _ \
  "$(curl -sk --max-time 30 "${RES[@]}" -b "$NJAR" "$D/apps")"
rm -f "$PJAR" "$NJAR"
# Back to policies in effect, for the suites that follow.
pg "UPDATE legal_announcements SET effective_at = announced_at" >/dev/null
