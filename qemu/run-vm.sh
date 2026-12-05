#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# Boot a local Debian 13 VM in QEMU that mimics a fresh VPS, for testing the
# OpenTofu configuration in ../terraform.
#
#   ./run-vm.sh            # download image (once), create disks, boot VM in background
#   VM=cm-1 ./run-vm.sh    # another VM of the multi-region cluster (see run-cluster.sh)
#   ./destroy-vm.sh        # stop the VMs and delete their disks
#
# VMs (bridge network only, except eu-1): eu-1 is 203.0.113.10, the control
# plane's server, in .work/; et-1 (.11) and cm-1 (.12) are other servers, each
# in .work/<name>/. They share the base image, the SSH key and the test lock.
#
# Networking (NET=bridge|user, default: bridge when net-setup.sh was run):
#   bridge  the VM is 203.0.113.10 on the virtual network created by
#           `sudo qemu/net-setup.sh`, with real ports 22/80/443, like a VPS.
#   user    QEMU user-mode networking, no setup needed; ports forwarded on
#           127.0.0.1: 2222 -> 22 (ssh), 8080 -> 80, 8443 -> 443.
# The chosen values are written to .work/net.env for the test scripts.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORK="${WORK:-$HERE/.work}"
VM="${VM:-eu-1}"
case "$VM" in
  eu-1) DIR="$WORK"        TAP=fctap0 VM_MAC=52:54:00:fc:00:10 VM_IP=203.0.113.10 VM_HOSTNAME=fodycloud-test ;;
  et-1) DIR="$WORK/$VM"    TAP=fctap1 VM_MAC=52:54:00:fc:00:11 VM_IP=203.0.113.11 VM_HOSTNAME=fodycloud-et1 ;;
  cm-1) DIR="$WORK/$VM"    TAP=fctap2 VM_MAC=52:54:00:fc:00:12 VM_IP=203.0.113.12 VM_HOSTNAME=fodycloud-cm1 ;;
  *) echo "VM must be eu-1, et-1 or cm-1" >&2; exit 2 ;;
esac
IMAGE_URL_BASE="https://cloud.debian.org/images/cloud/trixie/latest"
IMAGE_NAME="debian-13-genericcloud-amd64.qcow2"
VM_CPUS="${VM_CPUS:-4}"
VM_MEM="${VM_MEM:-4096}"
ROOT_SIZE="${ROOT_SIZE:-40G}"
DATA_SIZE="${DATA_SIZE:-20G}"
if [[ -z "${NET:-}" ]]; then
  if ip link show "$TAP" >/dev/null 2>&1; then NET=bridge; else NET=user; fi
fi
case "$NET" in
  bridge)
    ip link show "$TAP" >/dev/null 2>&1 || { echo "TAP $TAP not found: run 'sudo qemu/net-setup.sh' first (or NET=user)." >&2; exit 1; }
    HOST=$VM_IP SSH_PORT=22 HTTP_PORT=80 HTTPS_PORT=443
    NETDEV=(-netdev "tap,id=n0,ifname=$TAP,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=$VM_MAC") ;;
  user)
    [[ "$VM" == eu-1 ]] || { echo "VM=$VM needs the bridge network (sudo qemu/net-setup.sh)." >&2; exit 1; }
    HOST=127.0.0.1 SSH_PORT="${SSH_PORT:-2222}" HTTP_PORT="${HTTP_PORT:-8080}" HTTPS_PORT="${HTTPS_PORT:-8443}"
    NETDEV=(-netdev "user,id=n0,hostfwd=tcp:127.0.0.1:${SSH_PORT}-:22,hostfwd=tcp:127.0.0.1:${HTTP_PORT}-:80,hostfwd=tcp:127.0.0.1:${HTTPS_PORT}-:443"
            -device "virtio-net-pci,netdev=n0,mac=$VM_MAC") ;;
  *) echo "NET must be 'bridge' or 'user'" >&2; exit 2 ;;
esac

mkdir -p "$WORK/image" "$DIR"
cd "$WORK"

if [[ -f test.lock ]] && ! flock -n -s test.lock true; then # shared: other VMs may check at the same time
  echo "A test suite is using the VMs; wait for it to finish or stop it first." >&2
  exit 1
fi
cd "$DIR"
if [[ -f vm.pid ]] && kill -0 "$(cat vm.pid)" 2>/dev/null; then
  echo "VM $VM already running (pid $(cat vm.pid)). Run ./destroy-vm.sh first." >&2
  exit 1
fi

# 1. Base cloud image (downloaded once, checksum verified)
if [[ ! -f "$WORK/image/$IMAGE_NAME.verified" ]]; then
  echo ">> Downloading $IMAGE_NAME"
  curl -fsSL --retry 3 -o "$WORK/image/$IMAGE_NAME" "$IMAGE_URL_BASE/$IMAGE_NAME"
  curl -fsSL -o "$WORK/image/SHA512SUMS" "$IMAGE_URL_BASE/SHA512SUMS"
  (cd "$WORK/image" && grep " $IMAGE_NAME\$" SHA512SUMS | sha512sum -c -)
  touch "$WORK/image/$IMAGE_NAME.verified"
fi

# 2. Disks: copy-on-write root overlay + empty data disk (becomes /var/lib/docker)
rm -f root.qcow2 data.qcow2 seed.iso
qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/image/$IMAGE_NAME" root.qcow2 "$ROOT_SIZE"
qemu-img create -q -f qcow2 data.qcow2 "$DATA_SIZE"

# 3. Throwaway SSH key for the test VM
KEY="$WORK/id_ed25519"
[[ -f "$KEY" ]] || ssh-keygen -q -t ed25519 -N '' -C fodycloud-qemu-test -f "$KEY"

# 4. cloud-init NoCloud seed: emulates what a VPS provider gives you —
#    a root login with your SSH key and nothing else.
mkdir -p seed
cat > seed/meta-data <<EOF
instance-id: $VM_HOSTNAME-$(date +%s)
local-hostname: $VM_HOSTNAME
EOF
cat > seed/user-data <<EOF
#cloud-config
disable_root: false
ssh_pwauth: true
users:
  - name: root
    lock_passwd: false
    ssh_authorized_keys:
      - $(cat "$KEY.pub")
chpasswd:
  expire: false
  users:
    - {name: root, password: insecure-test-password, type: text}
EOF
/usr/bin/genisoimage -quiet -output seed.iso -volid cidata -joliet -rock seed/user-data seed/meta-data

# 5. Boot
KVM_OPTS=(-cpu max)
if [[ -r /dev/kvm && -w /dev/kvm ]]; then KVM_OPTS=(-enable-kvm -cpu host); fi

qemu-system-x86_64 \
  -name "$VM_HOSTNAME" "${KVM_OPTS[@]}" \
  -machine q35 -smp "$VM_CPUS" -m "$VM_MEM" \
  -drive file=root.qcow2,if=virtio,format=qcow2 \
  -drive file=data.qcow2,if=virtio,format=qcow2 \
  -drive file=seed.iso,media=cdrom,readonly=on \
  "${NETDEV[@]}" \
  -display none -serial file:console.log \
  -daemonize -pidfile vm.pid

cat > net.env <<EOF
# Written by run-vm.sh: how to reach test VM $VM.
NET=$NET
HOST=$HOST
SSH_PORT=$SSH_PORT
HTTP_PORT=$HTTP_PORT
HTTPS_PORT=$HTTPS_PORT
EOF
echo ">> VM $VM started (pid $(cat vm.pid), network: $NET), console log: $DIR/console.log"
echo ">> Waiting for SSH on $HOST:$SSH_PORT ..."
for _ in $(seq 1 90); do
  if ssh -q -i "$KEY" -p "$SSH_PORT" -o BatchMode=yes -o ConnectTimeout=3 \
       -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
       "root@$HOST" 'cloud-init status --wait >/dev/null 2>&1; true'; then
    echo ">> VM $VM ready: ssh -i $KEY -p $SSH_PORT root@$HOST"
    exit 0
  fi
  sleep 2
done
echo "!! VM $VM did not become reachable over SSH; see $DIR/console.log" >&2
exit 1
