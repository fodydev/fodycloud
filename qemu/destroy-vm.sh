#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Stop the local test VMs and delete their disks (keeps the downloaded base
# image, the SSH key and the test CA).
#
#   ./destroy-vm.sh          # every VM (eu-1, et-1, cm-1)
#   VM=cm-1 ./destroy-vm.sh  # one of them
set -euo pipefail
WORK="${WORK:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/.work}"
cd "$WORK" 2>/dev/null || exit 0
if [[ -f test.lock ]] && ! flock -n -s test.lock true && [[ "${FORCE:-}" != 1 ]]; then
  echo "A test suite is using the VMs; wait for it to finish, stop it, or use FORCE=1." >&2
  exit 1
fi
destroy() { # destroy NAME DIR
  [[ -d "$2" ]] || return 0
  local pid
  if [[ -f "$2/vm.pid" ]]; then
    pid="$(cat "$2/vm.pid")"
    if kill -0 "$pid" 2>/dev/null; then
      kill "$pid"
      for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
    fi
  fi
  (cd "$2" && rm -rf vm.pid root.qcow2 data.qcow2 seed.iso seed console.log net.env)
  [[ "$1" == eu-1 ]] || rmdir "$2" 2>/dev/null || true
  echo ">> VM $1 destroyed"
}
case "${VM:-all}" in
  all)  destroy eu-1 "$WORK"; destroy et-1 "$WORK/et-1"; destroy cm-1 "$WORK/cm-1" ;;
  eu-1) destroy eu-1 "$WORK" ;;
  et-1|cm-1) destroy "$VM" "$WORK/$VM" ;;
  *) echo "VM must be eu-1, et-1 or cm-1" >&2; exit 2 ;;
esac
