# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as TOK_A, JAR or
# RES come from e2e-test.sh and earlier parts (hence SC2153 is off here).

section "Cleanup"
# A failure's evidence (the failed deployments' logs) before the apps go.
(( FAIL == 0 )) || collect_evidence
# Before the apps (and their deployments) are deleted: the whole suite's
# builds, restarts and rollbacks never ran two jobs of one app at once.
check "no two deployments of an app ever ran at the same time" bash -c '[[ -z "$1" ]] || { echo "overlapping (app: deployments): $1"; exit 1; }' _ \
  "$(psql_cp "$OVERLAPPING_JOBS_SQL" | tr '\n' ' ')"
# A request's ID follows it to the job it queued: the request line and the
# service's "deployment queued" carry the same request_id.
TRACE="e2e-trace-$RANDOM$RANDOM"
curl -sk --max-time 30 -o /dev/null -X POST --resolve "api.$DOMAIN:$HTTPS_PORT:$HOST" -H "Authorization: Bearer $TOK_A" \
  -H "X-Request-Id: $TRACE" "https://api.$DOMAIN:$HTTPS_PORT/v1/apps/$APP/restart"
check "a request's ID is on its request line and on the deployment it queued" bash -c \
  'grep -q "msg=request .*request_id=$2" <<<"$1" && grep -q "msg=\"deployment queued\".*request_id=$2" <<<"$1" || { echo "$1" | grep -- "$2"; exit 1; }' _ \
  "$(remote "journalctl CONTAINER_NAME=fodycloud-control-plane-1 --since '$RUN_STARTED UTC' -o cat --no-pager | grep -- '$TRACE'")" "$TRACE"
for _ in $(seq 1 60); do # the restart ends before the app is deleted
  [[ "$(psql_cp "SELECT count(*) FROM deployments d JOIN apps a ON a.id=d.app_id WHERE a.name='$APP' AND d.status IN ('queued','building','deploying')")" == 0 ]] && break
  sleep 2
done
check "delete without confirmation refused" expect 422 "$(api DELETE "/v1/apps/$APP?confirm=wrong" "$TOK_A")"
# Positive control for the removal check below (images are found by name).
check "the app's images are there before" remote "docker images -q --filter reference=fodycloud/app-$APP | grep -q ."
check "delete app" expect 204 "$(api DELETE "/v1/apps/$APP?confirm=$APP" "$TOK_A")"
check "containers and images removed" remote "! docker ps -a --filter label=fodycloud.app=$APP -q | grep -q . && ! docker images -q --filter reference=fodycloud/app-$APP | grep -q ."

# --- The platform's logs: kept across recreated containers, with the
# refusals' reasons, and never a secret. The whole run's journal is read
# (into files: it's too big for an argument).
CP_LOG="$(mktemp)" ALL_LOG="$(mktemp)" SECRETS_FILE="$(mktemp)"
remote "journalctl CONTAINER_NAME=fodycloud-control-plane-1 --since '$RUN_STARTED UTC' -o cat --no-pager" >"$CP_LOG"
remote "journalctl --since '$RUN_STARTED UTC' -o cat --no-pager; cat /var/log/fodycloud/bootstrap.log" >"$ALL_LOG"
# Part 25 recreates the control plane: the journal must hold both containers.
check "the control plane's lines from before it was recreated are still there" bash -c \
  '(( $1 >= 2 )) || { echo "$1 container(s) of the control plane in the journal"; exit 1; }' _ \
  "$(remote "journalctl CONTAINER_NAME=fodycloud-control-plane-1 --since '$RUN_STARTED UTC' -o export --output-fields=CONTAINER_ID | grep '^CONTAINER_ID=' | sort -u | wc -l")"
for line in 'msg="session refused"' 'msg="cross-origin request refused"' 'msg="sign-in refused"' 'msg="token refused"' 'msg="sessions and tokens revoked"'; do
  check "the log explains: $line (with its reason or who)" bash -c 'grep -F -- "$2" "$1" | grep -qE "reason=|user_id="' _ "$CP_LOG" "$line"
done
# Positive control: sessions and tokens appear only as their 8-hex prefix.
check "the log identifies sessions and tokens by their hash prefix (positive control)" grep -qE '(session|token)=[0-9a-f]{8}( |$)' "$ALL_LOG"
printf '%s\n' "$PASSWORD" >"$SECRETS_FILE"
# Only the tokens themselves (TOK_ID, for one, is a number).
for v in $(compgen -v TOK_); do [[ "${!v}" == fc_* || "${!v}" == fca_* ]] && printf '%s\n' "${!v}" >>"$SECRETS_FILE"; done
check "no token or password the suite used is in the logs ($(wc -l <"$SECRETS_FILE") values)" bash -c \
  '! grep -qF -f "$2" "$1" || { echo "found: $(grep -oF -f "$2" "$1" | head -3 | cut -c1-6)…"; exit 1; }' _ "$ALL_LOG" "$SECRETS_FILE"
check "no sealed value, password field or token, code or state in a URL is in the logs" bash -c \
  '! grep -E "fcs1:|password=|[?&](token|code|state)=" "$1" | head -3 | cut -c1-200 | grep .' _ "$ALL_LOG"
rm -f "$CP_LOG" "$ALL_LOG" "$SECRETS_FILE"
