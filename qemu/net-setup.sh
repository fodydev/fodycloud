#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later
# One-time host setup (run with sudo): a virtual network on which the test VMs
# behave like real VPSes on the internet.
#
#   sudo qemu/net-setup.sh                 # create (idempotent)
#   sudo qemu/net-setup.sh --delegate-apps # also send *.apps.<domain> to the nodes' DNS
#   qemu/net-setup.sh [--user NAME]        # same, from a root shell (default user:
#                                          # the owner of this repository checkout)
#   sudo qemu/net-teardown.sh              # remove everything again
#
# Layout (TEST-NET-3, 203.0.113.0/24: documentation space, never routed on the
# real internet and outside the RFC1918 ranges FodyCloud treats as private):
#
#   your PC  ── bridge fcbr0 ──  203.0.113.1      gateway + NAT to the real internet ("the internet")
#                                203.0.113.2-5    extra client addresses for tests (curl --interface)
#                                203.0.113.10     the test VM = "the VPS" (eu-1 in the cluster)
#                                203.0.113.11     cluster VM et-1 (+150 ms, 1% loss from the other VMs)
#                                203.0.113.12     cluster VM cm-1 (+220 ms, 1% loss from the other VMs)
#            └─ taps fctap0-2  (owned by you, so QEMU runs without root; fixed DHCP leases)
#
# Everything is managed by NetworkManager ("shared" mode gives DHCP, DNS for the
# VMs and NAT). It also:
#   - turns on NetworkManager's local dnsmasq resolver so that every
#     *.fodycloud.internal name resolves to the first VM on your PC (wildcard DNS);
#   - with --delegate-apps, sends apps.fodycloud.internal to the nodes' own DNS
#     servers (.10-.12) instead, as a registrar's NS delegation would
#     (--no-delegate-apps turns it off again; otherwise the setting is kept);
#   - simulates the intercontinental links between the cluster's VMs (tc netem
#     on the TAPs of et-1 and cm-1, for packets from the other VMs only: their
#     internet and your PC stay at full speed, as for a real VPS);
#   - creates the local test CA (qemu/ca-init.sh, name-constrained to
#     fodycloud.internal) and trusts it on this PC, so the test VMs'
#     ACME-issued certificates are valid in curl and browsers.
set -euo pipefail

BRIDGE=fcbr0
CON_BR=fodycloud-br
GATEWAY=203.0.113.1 VM_IP=203.0.113.10
# The VMs: TAP, NetworkManager connection, MAC, IP, DHCP name, and the netem
# settings of their link to the other VMs. netem delays the TAP's egress
# (towards the VM), so a round trip gets the delay once.
TAPS=(fctap0 fctap1 fctap2)
CONS=(fodycloud-tap fodycloud-tap1 fodycloud-tap2)
MACS=(52:54:00:fc:00:10 52:54:00:fc:00:11 52:54:00:fc:00:12)
IPS=(203.0.113.10 203.0.113.11 203.0.113.12)
NAMES=(fodycloud-test fodycloud-et1 fodycloud-cm1)
NETEM=("" "delay 150ms 15ms loss 1%" "delay 220ms 25ms loss 1%")
CLIENTS=(203.0.113.2 203.0.113.3 203.0.113.4 203.0.113.5)
DOMAIN=fodycloud.internal
DNSMASQ_CONF=/etc/NetworkManager/dnsmasq-shared.d/fodycloud.conf
DISPATCHER=/etc/NetworkManager/dispatcher.d/90-fodycloud-clients
NM_DNS_CONF=/etc/NetworkManager/conf.d/90-fodycloud-dns.conf
NM_DNSMASQ_CONF=/etc/NetworkManager/dnsmasq.d/fodycloud.conf
SYSTEM_CA=/usr/local/share/ca-certificates/fodycloud-test-ca.crt
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

[[ $EUID -eq 0 ]] || { echo "Run as root (sudo $0, or from a root shell)." >&2; exit 1; }
# The unprivileged user who will run QEMU and own the test CA files:
# --user NAME, else the sudo caller, else the owner of this repository checkout.
OWNER="" DELEGATE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --user) OWNER="${2:?--user needs a name}"; shift 2 ;;
    --delegate-apps) DELEGATE=1; shift ;;
    --no-delegate-apps) DELEGATE=0; shift ;;
    -h|--help) sed -n '2,32p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1 (usage: $0 [--user NAME] [--delegate-apps|--no-delegate-apps])" >&2; exit 2 ;;
  esac
done
OWNER="${OWNER:-${SUDO_USER:-$(stat -c %U "$HERE")}}"
OWNER_UID="$(id -u "$OWNER" 2>/dev/null)" || { echo "unknown user: $OWNER" >&2; exit 1; }
[[ "$OWNER_UID" != 0 ]] || { echo "Refusing to give the TAP devices to root (QEMU must run unprivileged): use --user NAME." >&2; exit 1; }
echo ">> Setting up for user $OWNER (uid $OWNER_UID)"
command -v nmcli >/dev/null || { echo "NetworkManager (nmcli) is required." >&2; exit 1; }
command -v tc >/dev/null || { echo "tc (iproute2) is required." >&2; exit 1; }
[[ -x /usr/sbin/dnsmasq ]] || { echo "dnsmasq is required for NetworkManager shared mode (apt install dnsmasq-base)." >&2; exit 1; }
if grep -q "203\.0\.113\." < <(ip -br addr) && ! grep -qx "$CON_BR" < <(nmcli -t -f NAME con show); then
  echo "203.0.113.0/24 is already used on this machine; refusing to continue." >&2; exit 1
fi

# The delegation of apps.$DOMAIN is kept as it is unless an option changes it.
if [[ -z "$DELEGATE" ]]; then
  DELEGATE=0
  if grep -qs "^server=/apps\.$DOMAIN/" "$NM_DNSMASQ_CONF"; then DELEGATE=1; fi
fi
delegation() {
  [[ "$DELEGATE" == 1 ]] || return 0
  echo "# apps.$DOMAIN is delegated to the nodes' own DNS servers (--delegate-apps)."
  for ip in "${IPS[@]}"; do echo "server=/apps.$DOMAIN/$ip"; done
}

echo ">> DHCP leases and DNS for the VMs ($DNSMASQ_CONF)"
install -d -m 0755 "$(dirname "$DNSMASQ_CONF")"
{
  echo "# Managed by fodycloud qemu/net-setup.sh — only used by NetworkManager's shared"
  echo "# dnsmasq on $BRIDGE (the VMs' DHCP/DNS); the host resolver is not affected."
  for i in "${!IPS[@]}"; do echo "dhcp-host=${MACS[$i]},${IPS[$i]},${NAMES[$i]},infinite"; done
  echo "address=/$DOMAIN/$VM_IP"
  delegation
} > "$DNSMASQ_CONF"

# link_cmds I: the tc commands of TAP I (one per line): a prio qdisc whose
# third band has netem, and a filter sending the packets from the other
# cluster VMs to it. Everything else (internet, this PC) isn't delayed.
link_cmds() {
  local i="$1" j
  [[ -n "${NETEM[$i]}" ]] || return 0
  echo "/usr/sbin/tc qdisc del dev ${TAPS[$i]} root 2>/dev/null"
  echo "/usr/sbin/tc qdisc add dev ${TAPS[$i]} root handle 1: prio bands 3 priomap 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1"
  echo "/usr/sbin/tc qdisc add dev ${TAPS[$i]} parent 1:3 handle 30: netem ${NETEM[$i]}"
  for j in "${!IPS[@]}"; do
    [[ "$j" == "$i" ]] && continue
    echo "/usr/sbin/tc filter add dev ${TAPS[$i]} parent 1: protocol ip prio 1 u32 match ip src ${IPS[$j]}/32 flowid 1:3"
  done
}

# NetworkManager "shared" mode keeps a single address, so the extra client
# addresses are added by a dispatcher hook whenever the bridge comes up. The
# same hook puts the simulated links back on a cluster TAP when it comes up
# (a qdisc goes away with its device).
echo ">> Extra client addresses ${CLIENTS[*]} and simulated links ($DISPATCHER)"
{
  echo "#!/bin/sh"
  echo "# Managed by fodycloud qemu/net-setup.sh: extra \"internet client\" addresses on"
  echo "# $BRIDGE, and the simulated intercontinental links of the cluster's VMs."
  echo "[ \"\$2\" = \"up\" ] || exit 0"
  echo "case \"\$1\" in"
  echo "  $BRIDGE) for ip in ${CLIENTS[*]}; do /usr/sbin/ip addr replace \"\$ip/32\" dev $BRIDGE; done ;;"
  for i in "${!TAPS[@]}"; do
    if [[ -n "${NETEM[$i]}" ]]; then
      echo "  ${TAPS[$i]})"
      link_cmds "$i" | sed 's/^/    /'
      echo "    ;;"
    fi
  done
  echo "esac"
} > "$DISPATCHER"
chmod 0755 "$DISPATCHER"

echo ">> Bridge $BRIDGE ($CON_BR): $GATEWAY/24, shared to the internet"
if grep -qx "$CON_BR" < <(nmcli -t -f NAME con show); then
  nmcli con modify "$CON_BR" ipv4.method shared ipv4.addresses "$GATEWAY/24" ipv6.method disabled bridge.stp no
else
  nmcli con add type bridge ifname "$BRIDGE" con-name "$CON_BR" \
    ipv4.method shared ipv4.addresses "$GATEWAY/24" ipv6.method disabled \
    bridge.stp no connection.autoconnect yes >/dev/null
fi

for i in "${!TAPS[@]}"; do
  TAP=${TAPS[$i]} CON_TAP=${CONS[$i]}
  echo ">> TAP $TAP ($CON_TAP), owned by uid $OWNER_UID, attached to $BRIDGE"
  if grep -qx "$CON_TAP" < <(nmcli -t -f NAME con show); then
    nmcli con modify "$CON_TAP" tun.mode tap tun.owner "$OWNER_UID" tun.vnet-hdr yes tun.multi-queue no \
      connection.master "$BRIDGE" connection.slave-type bridge
  else
    nmcli con add type tun ifname "$TAP" con-name "$CON_TAP" \
      tun.mode tap tun.owner "$OWNER_UID" tun.vnet-hdr yes tun.multi-queue no \
      connection.master "$BRIDGE" connection.slave-type bridge connection.autoconnect yes >/dev/null
  fi
done

nmcli con up "$CON_BR" >/dev/null
for con in "${CONS[@]}"; do nmcli con up "$con" >/dev/null; done
# In case the hook ran before this script finished:
apply_links() {
  for ip in "${CLIENTS[@]}"; do ip addr replace "$ip/32" dev "$BRIDGE"; done
  local cmd
  for i in "${!TAPS[@]}"; do
    while IFS= read -r cmd; do eval "$cmd" || true; done < <(link_cmds "$i")
  done
}
apply_links

echo ">> Checks"
ip -br addr show "$BRIDGE"
for TAP in "${TAPS[@]}"; do
  if grep -q "tun type tap.*user $OWNER_UID\|user $OWNER_UID" < <(ip -d link show "$TAP"); then
    echo "   $TAP is a TAP owned by uid $OWNER_UID ($(tc qdisc show dev "$TAP" | grep -o 'netem.*' || echo 'no added latency'))"
    grep -q . < <(tc filter show dev "$TAP") && echo "     delayed: packets from $(tc filter show dev "$TAP" | grep -c 'match') other VM(s) only"
  else
    ip -d link show "$TAP"
    echo "WARNING: could not confirm the ownership of $TAP" >&2
  fi
done
# Recent NetworkManager enables forwarding per interface (bridge + uplink), not globally.
if [[ "$(cat /proc/sys/net/ipv4/ip_forward)" == 1 || "$(cat /proc/sys/net/ipv4/conf/$BRIDGE/forwarding)" == 1 ]]; then
  echo "   IPv4 forwarding enabled on $BRIDGE (NAT by NetworkManager)"
else
  echo "WARNING: IPv4 forwarding is off on $BRIDGE; the VMs will not reach the internet" >&2
fi
echo ">> Wildcard DNS on this PC: *.$DOMAIN -> $VM_IP (NetworkManager dnsmasq)"
install -d -m 0755 "$(dirname "$NM_DNS_CONF")" "$(dirname "$NM_DNSMASQ_CONF")"
cat > "$NM_DNS_CONF" <<EOF
# Managed by fodycloud qemu/net-setup.sh: use NetworkManager's local dnsmasq
# resolver (needed for the *.$DOMAIN wildcard). Remove with net-teardown.sh.
[main]
dns=dnsmasq
EOF
{
  echo "# Managed by fodycloud qemu/net-setup.sh: the test VM answers for every name under $DOMAIN."
  echo "address=/$DOMAIN/$VM_IP"
  delegation
} > "$NM_DNSMASQ_CONF"
if ! grep -q '^nameserver 127\.0\.0\.1' /etc/resolv.conf; then
  echo "   restarting NetworkManager to switch to its dnsmasq resolver (network drops for a few seconds)"
  systemctl restart NetworkManager
  for _ in $(seq 1 30); do grep -q '^nameserver 127\.0\.0\.1' /etc/resolv.conf && break; sleep 1; done
  nmcli con up "$CON_BR" >/dev/null 2>&1 || true
  for con in "${CONS[@]}"; do nmcli con up "$con" >/dev/null 2>&1 || true; done
else
  nmcli general reload dns-full
  # The shared dnsmasq (the VMs' DHCP and DNS) reads its files when the bridge comes up.
  nmcli con up "$CON_BR" >/dev/null 2>&1 || true
  for con in "${CONS[@]}"; do nmcli con up "$con" >/dev/null 2>&1 || true; done
fi
apply_links
if [[ "$DELEGATE" == 1 ]]; then
  echo "   apps.$DOMAIN is delegated to the nodes' DNS servers (${IPS[*]}): it answers while the VMs run"
else
  grep -q "$VM_IP" < <(getent hosts "anything.apps.$DOMAIN") && echo "   anything.apps.$DOMAIN -> $VM_IP" \
    || echo "WARNING: wildcard DNS not active yet (check /etc/resolv.conf points to 127.0.0.1)" >&2
fi

echo ">> Local test CA (trusted by this PC, valid only for $DOMAIN)"
runuser -u "$OWNER" -- "$HERE/ca-init.sh"
install -m 0644 "$HERE/.work/ca/root.crt" "$SYSTEM_CA"
update-ca-certificates >/dev/null 2>&1 && echo "   added to the system trust store (curl, wget, Go, Python…)"
OWNER_HOME="$(getent passwd "$OWNER" | cut -d: -f6)"
if command -v certutil >/dev/null && [[ -d "$OWNER_HOME/.pki/nssdb" ]]; then
  runuser -u "$OWNER" -- certutil -d "sql:$OWNER_HOME/.pki/nssdb" -D -n "FodyCloud Test CA" >/dev/null 2>&1 || true
  runuser -u "$OWNER" -- certutil -d "sql:$OWNER_HOME/.pki/nssdb" -A -t "C,," -n "FodyCloud Test CA" -i "$HERE/.work/ca/root.crt" \
    && echo "   added to Chromium/Chrome (NSS database)"
else
  echo "   Chromium/Chrome: install libnss3-tools and re-run this script, or import qemu/.work/ca/root.crt manually"
fi
echo "   Firefox: Settings > Privacy & Security > Certificates > View Certificates > Authorities > Import"
echo "            qemu/.work/ca/root.crt and tick \"Trust this CA to identify websites\""
echo
echo "Done. Start the VM with qemu/run-vm.sh; it is reachable as https://dashboard.$DOMAIN"
echo "(/etc/hosts lines for $DOMAIN are no longer needed; remove old ones pointing to 127.0.0.1)."
