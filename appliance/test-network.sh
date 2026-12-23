#!/usr/bin/env bash
# Checks kurnik-appliance-network against a scratch root directory
# (KURNIK_APPLIANCE_ROOT): it only writes files there and runs nothing.
# Needs python3. Run by the appliance workflow; quick enough for scripts/check.
set -euo pipefail
tool="$(cd "$(dirname "$0")" && pwd)/rootfs/usr/local/sbin/kurnik-appliance-network"
root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
export KURNIK_APPLIANCE_ROOT="$root"
fail() { echo "FAIL: $*" >&2; exit 1; }
net() { python3 -I "$tool" "$@"; }

mkdir -p "$root"/sys/class/net/{lo,ens18/device,ens19/device} "$root"/etc/netplan \
  "$root"/etc/cloud/cloud.cfg.d "$root"/var/lib/kurnik-data "$root"/home/kurnik
echo 00:00:00:00:00:00 >"$root/sys/class/net/lo/address"
echo bc:24:11:00:00:01 >"$root/sys/class/net/ens18/address"
echo bc:24:11:00:00:02 >"$root/sys/class/net/ens19/address"
echo 'network: {version: 2}' >"$root/etc/netplan/50-cloud-init.yaml"
key="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExample admin@example"

# Refused input, nothing written.
for bad in "--address 192.0.2.10 --gateway 192.0.2.1 --dns 192.0.2.53" \
  "--address 192.0.2.10/24 --gateway 198.51.100.1 --dns 192.0.2.53" \
  "--address 192.0.2.0/24 --gateway 192.0.2.1 --dns 192.0.2.53" \
  "--address 192.0.2.10/24 --gateway 192.0.2.10 --dns 192.0.2.53" \
  "--address 192.0.2.10/24 --gateway 192.0.2.1 --dns nameserver" \
  "--address 2001:db8::10/64 --gateway 2001:db8::1 --dns 192.0.2.53" \
  "--address 192.0.2.10/24 --gateway 192.0.2.1 --dns 192.0.2.53 --ssh-key nonsense"; do
  # shellcheck disable=SC2086
  if net $bad --yes 2>/dev/null; then fail "accepted: $bad"; fi
done
if net --address 192.0.2.10/24 --gateway 192.0.2.1 --dns 192.0.2.53 2>/dev/null; then fail "applied without --yes"; fi
if net --address 192.0.2.10/24 --gateway 192.0.2.1 --dns 192.0.2.53 --yes \
  --ssh-key "$(printf 'ssh-ed25519 AAAA a\ncommand="x" ssh-ed25519 AAAA b')" 2>/dev/null; then fail "accepted a key with a newline"; fi
[ ! -e "$root/etc/netplan/60-kurnik-appliance.yaml" ] || fail "refused input wrote a file"

# Set without asking, on the second device.
net --address 192.0.2.10/24 --gateway 192.0.2.1 --dns "192.0.2.53, 192.0.2.54" --ssh-key "$key" \
  --interface ens19 --yes
np="$root/etc/netplan/60-kurnik-appliance.yaml"
grep -q 'macaddress: "bc:24:11:00:00:02"' "$np" || fail "wrong device: $(cat "$np")"
grep -q 'addresses: \["192.0.2.10/24"\]' "$np" || fail "address missing"
grep -q 'via: "192.0.2.1"' "$np" || fail "gateway missing"
grep -q 'addresses: \["192.0.2.53", "192.0.2.54"\]' "$np" || fail "DNS missing"
[ "$(stat -c %a "$np")" = 600 ] || fail "netplan file is not 0600"
[ ! -e "$root/etc/netplan/50-cloud-init.yaml" ] || fail "cloud-init's netplan file was kept"
grep -q 'config: disabled' "$root/etc/cloud/cloud.cfg.d/99-kurnik-appliance-network.cfg" ||
  fail "cloud-init's network config is not off"
cmp -s "$np" "$root/var/lib/kurnik-data/network/60-kurnik-appliance.yaml" || fail "not saved on the data disk"
grep -qxF "$key" "$root/home/kurnik/.ssh/authorized_keys" || fail "SSH key missing"
if python3 -c 'import yaml' 2>/dev/null; then
  python3 -c 'import sys, yaml; d = yaml.safe_load(open(sys.argv[1])); assert d["network"]["ethernets"]["kurnik0"]["routes"][0]["via"] == "192.0.2.1"' "$np"
fi

# A new OS disk: the boot step restores from the data disk.
rm "$np" "$root/etc/cloud/cloud.cfg.d/99-kurnik-appliance-network.cfg" "$root/home/kurnik/.ssh/authorized_keys"
KURNIK_APPLIANCE_TEST_ADDRESS=192.0.2.10 net --boot --wait 0 </dev/null
cmp -s "$np" "$root/var/lib/kurnik-data/network/60-kurnik-appliance.yaml" || fail "boot did not restore"
grep -qxF "$key" "$root/home/kurnik/.ssh/authorized_keys" || fail "boot did not restore the SSH key"
[ "$(grep -cxF "$key" "$root/home/kurnik/.ssh/authorized_keys")" = 1 ] || fail "key added twice"
# A key removed later stays removed: boot restores only onto a new OS disk.
: >"$root/home/kurnik/.ssh/authorized_keys"
KURNIK_APPLIANCE_TEST_ADDRESS=192.0.2.10 net --boot --wait 0 </dev/null
[ ! -s "$root/home/kurnik/.ssh/authorized_keys" ] || fail "a removed key came back"

# No settings at all: DHCP on every device, and only until the next boot.
rm -r "$np" "$root/var/lib/kurnik-data/network"
KURNIK_APPLIANCE_TEST_ADDRESS=192.0.2.10 net --boot --wait 0 </dev/null
dhcp="$root/run/netplan/60-kurnik-appliance-dhcp.yaml"
[ "$(grep -c 'dhcp4: true, accept-ra: false' "$dhcp")" = 2 ] || fail "no DHCP on both devices: $(cat "$dhcp")"
[ ! -e "$np" ] && [ ! -e "$root/var/lib/kurnik-data/network" ] || fail "DHCP was saved as settings"
if python3 -c 'import yaml' 2>/dev/null; then
  python3 -c 'import sys, yaml; assert len(yaml.safe_load(open(sys.argv[1]))["network"]["ethernets"]) == 2' "$dhcp"
fi
# Not next to other settings, such as cloud-init's.
rm "$dhcp"
echo 'network: {version: 2}' >"$root/etc/netplan/50-cloud-init.yaml"
KURNIK_APPLIANCE_TEST_ADDRESS=192.0.2.10 net --boot --wait 0 </dev/null
[ ! -e "$dhcp" ] || fail "DHCP although cloud-init set the network"
rm "$root/etc/netplan/50-cloud-init.yaml"
KURNIK_APPLIANCE_TEST_ADDRESS=192.0.2.10 net --boot --wait 0 </dev/null

# The dialog: wrong answers are asked again.
printf '%s\n' 2 198.51.100.300/24 198.51.100.10/24 203.0.113.1 198.51.100.1 '198.51.100.53 198.51.100.54' '' maybe yes |
  KURNIK_APPLIANCE_TEST_ADDRESS=198.51.100.10 net >"$root/dialog.out"
grep -q 'is not an address with prefix length' "$root/dialog.out" || fail "bad address was not refused"
grep -q 'is not in 198.51.100.0/24' "$root/dialog.out" || fail "bad gateway was not refused"
grep -q 'answer yes or no' "$root/dialog.out" || fail "bad yes/no was not refused"
grep -q 'macaddress: "bc:24:11:00:00:02"' "$np" || fail "dialog: wrong device"
grep -q 'addresses: \["198.51.100.10/24"\]' "$np" || fail "dialog: address missing"
[ ! -e "$dhcp" ] || fail "DHCP stayed next to the settings"

net --reset >/dev/null
[ ! -e "$np" ] && [ ! -e "$root/var/lib/kurnik-data/network/60-kurnik-appliance.yaml" ] || fail "reset left settings"
echo "kurnik-appliance-network: all checks passed"
