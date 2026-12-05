# shellcheck shell=bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Shared by the host scripts (backup.sh, health.sh); sourced after host.env,
# from /opt/fodycloud.

# notify SUBJECT BODY emails the admins. On a node, the agent sends the alert
# to the control plane, which emails it.
notify() {
  local cmd=(control-plane fodycloud admin notify)
  [[ "${ROLE:-control}" == node ]] && cmd=(node-agent fodycloud node notify)
  docker compose exec -T "${cmd[@]}" --subject "$1" --body "$2" >/dev/null 2>&1 ||
    echo "WARNING: could not send the alert: $1" >&2
}

# host_record NAME VALUE writes what the server's health report reads
# (internal/health): /var/lib/fodycloud-host/NAME, atomically. Never keys.
host_record() {
  install -d -m 0755 /var/lib/fodycloud-host
  echo "$2" > "/var/lib/fodycloud-host/$1.tmp"
  mv "/var/lib/fodycloud-host/$1.tmp" "/var/lib/fodycloud-host/$1"
}
