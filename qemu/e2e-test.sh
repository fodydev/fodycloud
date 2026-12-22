#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# End-to-end test of the FodyCloud control plane on the QEMU VM:
# accounts and tokens, repository validation, Railpack build, deployment with
# plan limits, admin plan assignment and expiry, env vars, isolation between
# users, the MCP server and the dashboard.
#
#   ./e2e-test.sh            (after run-vm.sh + tofu apply; takes ~20 minutes)
#
# The checks live in e2e/NN-*.sh, one file per area, sourced in order: later
# parts reuse the users, tokens and apps of earlier ones.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=qemu/testlib.sh
source "$HERE/testlib.sh"
SAMPLE_REPO="${SAMPLE_REPO:-https://github.com/heroku/node-js-getting-started}"
SAMPLE_MARKER="${SAMPLE_MARKER:-Getting Started}" # text the sample app's home page contains
APP="e2e-node"
# shellcheck disable=SC2034 # used by the e2e/ parts
A_EMAIL="student-a@$DOMAIN" B_EMAIL="student-b@$DOMAIN" PASSWORD="e2e-password-123"

# shellcheck source=qemu/e2e/lib.sh
source "$HERE/e2e/lib.sh"
command -v jq >/dev/null || { echo "jq is required"; exit 1; }

# shared_state PART: the parts share student A's dashboard session ($JAR,
# from part 10) and API token (TOK_A). The first time one stops working, it
# says after which part, with what the cookie jar holds (names and expiry,
# never values). A note, not a check: some parts end them on purpose (bans).
SHARED_BROKEN=""
shared_state() {
  local part="$1" code
  if [[ -n "${JAR:-}" && "$SHARED_BROKEN" != *jar* ]]; then
    code="$(curl -sk --max-time 20 "${RES[@]}" -b "$JAR" -o /dev/null -w '%{http_code}' "$D/apps")"
    if [[ "$code" != 200 ]]; then
      SHARED_BROKEN+=" jar"
      echo "  NOTE student A's dashboard session stopped working after $part ($(date '+%H:%M:%S')): GET /apps -> $code"
      if [[ -f "$JAR" ]]; then
        echo "       jar: $(stat -c '%s bytes, modified %y' "$JAR"); cookies:" \
          "$(awk '!/^# / && NF >= 7 { sub(/^#HttpOnly_/, "", $1); printf "%s %s (expires %s) ", $1, $6, $5 }' "$JAR")"
      else
        echo "       jar: the file $JAR is gone"
      fi
    fi
  fi
  if [[ -n "${TOK_A:-}" && "$SHARED_BROKEN" != *token* ]]; then
    code="$(status_of "$(api GET /v1/me "$TOK_A")")"
    if [[ "$code" != 200 ]]; then
      SHARED_BROKEN+=" token"
      echo "  NOTE student A's API token stopped working after $part ($(date '+%H:%M:%S')): GET /v1/me -> $code"
    fi
  fi
}

for part in "$HERE"/e2e/[0-9][0-9]-*.sh; do
  # shellcheck source=/dev/null
  source "$part"
  shared_state "$(basename "$part")"
done
finish
