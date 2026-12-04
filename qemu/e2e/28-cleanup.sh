# shellcheck shell=bash disable=SC2153
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Part of e2e-test.sh (sourced in order). Variables such as TOK_A, JAR or
# RES come from e2e-test.sh and earlier parts (hence SC2153 is off here).

section "Cleanup"
# Before the apps (and their deployments) are deleted: the whole suite's
# builds, restarts and rollbacks never ran two jobs of one app at once.
check "no two deployments of an app ever ran at the same time" bash -c '[[ -z "$1" ]] || { echo "overlapping (app: deployments): $1"; exit 1; }' _ \
  "$(remote "cd /opt/fodycloud && docker compose exec -T postgres psql -U fodycloud -d fodycloud -tAc \"$OVERLAPPING_JOBS_SQL\"" | tr '\n' ' ')"
check "delete without confirmation refused" expect 422 "$(api DELETE "/v1/apps/$APP?confirm=wrong" "$TOK_A")"
check "delete app" expect 204 "$(api DELETE "/v1/apps/$APP?confirm=$APP" "$TOK_A")"
check "containers and images removed" remote "! docker ps -a --filter label=fodycloud.app=$APP -q | grep -q . && ! docker images -q --filter label=fodycloud.app=$APP | grep -q ."
