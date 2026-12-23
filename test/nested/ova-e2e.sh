#!/usr/bin/env bash
# Imports the appliance's OVA into the throwaway Proxmox of pve-up.sh as the
# Proxmox UI does, with nothing but what Proxmox proposes, a storage and a
# bridge, and checks that it boots, gets an address from DHCP, takes its
# second disk for its state and serves the setup wizard (issue #137). Then
# replaces its OS disk with the qcow2, as docs/appliance.md says for an
# upgrade, and checks that the state stayed. Usage:
#
#   test/nested/ova-e2e.sh APPLIANCE.ova APPLIANCE.qcow2
#
# Needs: pve-up.sh run before (WORK holds its key and token), curl, jq, ssh.
set -euo pipefail
trap 'echo "ova-e2e.sh: line $LINENO failed: $BASH_COMMAND" >&2' ERR

OVA="$(realpath "${1:?usage: ova-e2e.sh APPLIANCE.ova APPLIANCE.qcow2}")"
QCOW2="$(realpath "${2:?usage: ova-e2e.sh APPLIANCE.ova APPLIANCE.qcow2}")"
WORK="${WORK:-/mnt/kurnik-ci}"
VMID=7051
NET=203.0.113 # a vnet of its own, routed by pve-up.sh through Proxmox
ADDR="$NET.51"

step() { printf '\n==> %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
pve() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 \
  -i "$WORK/id_ed25519" root@192.0.2.10 "$@"; }

step "A network with DHCP: vnet kova, $NET.0/24"
pve "set -eu
  pvesh create /cluster/sdn/vnets --vnet kova --zone kurnik
  pvesh create /cluster/sdn/vnets/kova/subnets --subnet $NET.0/24 --type subnet --gateway $NET.1 --snat 1
  pvesh set /cluster/sdn
  for _ in \$(seq 30); do ip link show kova >/dev/null 2>&1 && break; sleep 2; done
  command -v dnsmasq >/dev/null || apt-get install -y -qq dnsmasq-base >/dev/null
  dnsmasq --interface=kova --bind-interfaces --port=0 --dhcp-range=$ADDR,$ADDR,1h \
    --dhcp-option=option:router,$NET.1 --dhcp-option=option:dns-server,1.1.1.1 --dhcp-leasefile=/root/kova.leases"

step "What Proxmox proposes for the OVA"
volume=import/kurnik-appliance.ova
# Proxmox extracts the OVA on a storage for disk images: docs/appliance.md.
pve "pvesm set local --content iso,vztmpl,backup,snippets,import,images"
pve "mkdir -p /var/lib/vz/import && cat > /var/lib/vz/$volume" <"$OVA"
meta="$(pve "pvesh get /nodes/pve/storage/local/import-metadata --volume $volume --output-format json")"
jq . <<<"$meta"
# As the UI: the proposed settings, each disk imported to the chosen storage,
# each network card on the chosen bridge.
args="$(jq -r '
  (."create-args" | to_entries[] | "--\(.key) \(.value | tostring | @sh)"),
  (.disks | to_entries[] | "--\(.key) " + ("ci-thin:0,import-from=" + (.value | if type == "object" then .volid else . end) | @sh)),
  (.net // {} | to_entries[] | "--\(.key) " + ("model=\(.value.model),bridge=kova" | @sh))' <<<"$meta" | tr '\n' ' ')"
echo "qm create $VMID $args"
start=$SECONDS
pve "qm create $VMID --import-working-storage local $args" | grep -v '%' || fail "the import failed"
echo "measured: the import took $((SECONDS - start)) s"
pve "qm config $VMID"

start_vm() {
  local start=$SECONDS page
  pve "qm start $VMID"
  until page="$(curl -sk --connect-timeout 5 "https://$ADDR/")" && [ -n "$page" ]; do
    if ((SECONDS - start > 600)); then
      pve "qm status $VMID --verbose; cat /root/kova.leases"
      fail "the wizard does not answer 600 s after start"
    fi
    sleep 5
  done
  echo "measured: the wizard answers $((SECONDS - start)) s after start"
  grep -qi kurnik <<<"$page" || fail "that is not the wizard: ${page:0:300}"
}
# The wizard's certificate is part of the appliance's state.
certificate() { openssl s_client -connect "$ADDR:443" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256; }

step "It boots as imported"
start_vm
before="$(certificate)"

step "Its state is on the second disk"
pve "qm shutdown $VMID --timeout 180" || pve "qm stop $VMID"
label="$(pve "dev=\$(pvesm path \$(qm config $VMID | sed -n 's/^sata1: \([^,]*\).*/\1/p')); lvchange -ay -K \"\${dev#/dev/}\" 2>/dev/null || true; blkid -o value -s LABEL \"\$dev\"")"
[ "$label" = kurnik-data ] || fail "the second disk is '$label', not the appliance's data disk"
step "A new OS disk, as in an upgrade"
pve "rm /var/lib/vz/$volume; cat > /var/lib/vz/import/kurnik-appliance.qcow2" <"$QCOW2"
pve "set -eu
  qm set $VMID --delete sata0
  qm config $VMID | grep ^unused
  qm disk unlink $VMID --idlist unused0 --force
  qm set $VMID --sata0 ci-thin:0,import-from=local:import/kurnik-appliance.qcow2 --boot order=sata0" | grep -v '%'
start_vm
[ "$(certificate)" = "$before" ] || fail "the wizard has another certificate: the state is not the old one"
echo "The OVA works as imported and after an upgrade."
