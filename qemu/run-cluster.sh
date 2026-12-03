#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Boot the three VMs of the multi-region test cluster (bridge network only,
# see net-setup.sh):
#
#   eu-1  203.0.113.10  control plane + apps of region "eu"   4 GB, 4 CPUs
#   et-1  203.0.113.11  apps of region "et" (+150 ms link)    2.5 GB, 2 CPUs
#   cm-1  203.0.113.12  apps of region "cm" (+220 ms link)    2.5 GB, 2 CPUs
#
# Then: tofu -chdir=terraform apply -var-file=../qemu/test.tfvars -var-file=../qemu/test-cluster.tfvars
#       qemu/cluster-test.sh
# Stop them with ./destroy-vm.sh.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
for tap in fctap0 fctap1 fctap2; do
  ip link show "$tap" >/dev/null 2>&1 || { echo "TAP $tap not found: run 'sudo qemu/net-setup.sh' first." >&2; exit 1; }
done
export NET=bridge
# eu-1 first and alone when the base image or the SSH key is still missing,
# so the others don't race to download or create them.
if [[ -f "$HERE/.work/id_ed25519" ]] && compgen -G "$HERE/.work/image/*.verified" >/dev/null; then
  VM=eu-1 VM_MEM="${EU_MEM:-4096}" VM_CPUS="${EU_CPUS:-4}" "$HERE/run-vm.sh" &
  eu=$!
else
  VM=eu-1 VM_MEM="${EU_MEM:-4096}" VM_CPUS="${EU_CPUS:-4}" "$HERE/run-vm.sh"
  true & eu=$!
fi
VM=et-1 VM_MEM="${NODE_MEM:-2560}" VM_CPUS="${NODE_CPUS:-2}" "$HERE/run-vm.sh" &
et=$!
VM=cm-1 VM_MEM="${NODE_MEM:-2560}" VM_CPUS="${NODE_CPUS:-2}" "$HERE/run-vm.sh" &
cm=$!
rc=0
for pid in $eu $et $cm; do wait "$pid" || rc=1; done
(( rc == 0 )) || { echo "!! a VM failed to start; ./destroy-vm.sh removes them all" >&2; exit 1; }
echo ">> Cluster ready: eu-1 203.0.113.10, et-1 203.0.113.11, cm-1 203.0.113.12"
