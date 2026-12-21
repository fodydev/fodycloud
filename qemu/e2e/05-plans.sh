# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as TOK_A, JAR or
# RES come from e2e-test.sh and earlier parts (hence SC2153 is off here).

section "Admin plan assignment (no payment)"
check "admin assigns 'student' with CLI" fc admin set-plan --email "$A_EMAIL" --plan student --note e2e
check "limits updated live (1 cpu, 1g, 512 pids)" bash -c "[[ '$(limits_of)' == '1000000000 1073741824 512' ]]"
check "non-admin cannot assign plans via API" expect 403 \
  "$(api PUT "/v1/admin/users/$A_EMAIL/plan" "$TOK_A" '{"plan":"research"}')"
remote "cd /opt/fodycloud && docker compose exec -T postgres psql -U fodycloud -d fodycloud -qc \"UPDATE subscriptions SET valid_until = now() - interval '1 minute'\"" >/dev/null
check "expired subscription falls back to free" fc admin expire
check "limits back to free after expiry" bash -c "[[ '$(limits_of)' == '250000000 268435456 128' ]]"
check "plan change is audited" remote "cd /opt/fodycloud && docker compose exec -T postgres psql -U fodycloud -d fodycloud -tAc \
  \"SELECT count(*) FROM plan_changes p JOIN users u ON u.id=p.user_id WHERE u.email='$A_EMAIL' AND p.new_plan='student'\" | grep -qv '^0$'"

# --- The account budget: apps share the plan's memory_total, each by its size.
check "admin assigns 'budget' (512 MB for all apps)" fc admin set-plan --email "$A_EMAIL" --plan budget --note e2e
check "the app has the plan's largest size (1 cpu, 512 MB)" bash -c "[[ '$(limits_of)' == '1000000000 536870912 128' ]]"
check "the account reports what its apps hold" bash -c 'jq -e ".plan.memory_used_bytes == 536870912 and .plan.memory_total_bytes == 536870912" <<<"$1" >/dev/null' _ \
  "$(body_of "$(api GET /v1/me "$TOK_A")")"
check "a new app doesn't fit in what is left" expect 403 \
  "$(api POST /v1/apps "$TOK_A" "{\"name\":\"e2e-budget\",\"repo_url\":\"$SAMPLE_REPO\"}")" "your apps use 512 MB of the budget plan's 512 MB"
STARTED="$(remote "docker inspect -f '{{.State.StartedAt}}' $(container_of)")"
check "a smaller size is applied at once" expect 200 "$(api PUT "/v1/apps/$APP/size" "$TOK_A" '{"memory":"256m"}')" '"memory":"256m"'
check "...with the CPU share that follows (0.5 cpu, 256 MB)" bash -c "[[ '$(limits_of)' == '500000000 268435456 128' ]]"
check "...without restarting the app" test "$(remote "docker inspect -f '{{.State.StartedAt}}' $(container_of)")" = "$STARTED"
check "now a new app fits, with what is left" expect 202 \
  "$(api POST /v1/apps "$TOK_A" "{\"name\":\"e2e-budget\",\"repo_url\":\"$SAMPLE_REPO\"}")" '"memory":"256m"'
check "a bigger size that doesn't fit is refused" expect 403 "$(api PUT "/v1/apps/$APP/size" "$TOK_A" '{"memory":"512m"}')" "make an app smaller or stop one"
check "a size the plan doesn't offer is refused" expect 422 "$(api PUT "/v1/apps/$APP/size" "$TOK_A" '{"memory":"300m"}')" "128m, 256m, 512m"
# The dashboard session of 10-dashboard.sh doesn't exist yet: sign in here.
BJAR="$(mktemp)" BD="https://dashboard.$DOMAIN:$HTTPS_PORT" BRES=(--resolve "dashboard.$DOMAIN:$HTTPS_PORT:$HOST")
curl -sk -c "$BJAR" -o /dev/null "${BRES[@]}" -H "Origin: $BD" --data-urlencode "email=$A_EMAIL" --data-urlencode "password=$PASSWORD" "$BD/login"
check "the Settings tab offers the sizes, the ones that don't fit disabled" bash -c 'grep -q "action=\"/apps/'"$APP"'/size\"" <<<"$1" && grep -q "value=\"512m\" disabled>512 MB · 1 vCPU (doesn" <<<"$1"' _ \
  "$(curl -sk -b "$BJAR" "${BRES[@]}" "$BD/apps/$APP/settings")"
rm -f "$BJAR"
check "delete the second app" expect 204 "$(api DELETE "/v1/apps/e2e-budget?confirm=e2e-budget" "$TOK_A")"
check "back to the largest size once it fits" expect 200 "$(api PUT "/v1/apps/$APP/size" "$TOK_A" '{"memory":"512m"}')" '"memory":"512m"'
fc admin set-plan --email "$A_EMAIL" --plan free --note e2e >/dev/null
check "back on free: the app follows the plan (0.25 cpu, 256 MB)" bash -c "[[ '$(limits_of)' == '250000000 268435456 128' ]]"
