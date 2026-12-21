#!/usr/bin/env bash
# Step 1: the operator prepared Proxmox; only the checks.
set -u
. ~/kurnik-install/lib.sh
# DEVIATION: this check needs curl and jq, which the page installs only in step 2.
if ! command -v curl >/dev/null || ! command -v jq >/dev/null; then
  apt_update
  logged apt-1 sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y curl jq ||
    die "curl and jq, expected them installed, got an error"
fi

cd ~/kurnik-install || exit 1
cat > pve.sh <<'EOF'
PVE=https://192.0.2.10:8006
pve() {
  curl -fsSk -K <(printf 'header = "Authorization: PVEAPIToken=%s"\n' "$(cat ~/kurnik-install/token)") \
    "$PVE/api2/json/$1"
}
EOF
. ./pve.sh

v=$(pve version | jq -r .data.version)
[ -n "$v" ] || die "Proxmox API, expected an answer to 'version', got none"
if ver_ge "$v" 9.2; then ok "Proxmox VE $v"; else bad "Proxmox VE version, expected 9.2 or later, got '$v'"; fi
v=$(pve nodes/pve/apt/versions | jq -r '.data[] | select(.Package == "libpve-access-control") | .OldVersion')
if [ -n "$v" ] && ver_ge "$v" 9.2.3; then ok "libpve-access-control $v"; else bad "libpve-access-control, expected 9.2.3 or later, got '$v'"; fi
expect "datacenter firewall" '{"enable":1,"policy_in":"ACCEPT"}' \
  "$(pve cluster/firewall/options | jq -c '.data | {enable, policy_in}')"
expect "SDN zone kurnik (applied)" simple \
  "$(pve 'cluster/sdn/zones?running=1' | jq -r '.data[] | select(.zone == "kurnik") | .type')"
v=$(pve storage/ci-thin | jq -r .data.content)
case ",$v," in *,images,*) ok "storage ci-thin: $v";; *) bad "storage ci-thin, expected content images, got '$v'";; esac
v=$(pve nodes/pve/storage | jq -r '.data[] | select(.content | test("import")) | .storage')
if grep -qx local <<<"$v"; then ok "storages with import: $(echo $v)"; else bad "import storage, expected local, got '$v'"; fi
expect "Permissions.Modify on /" 1 "$(pve access/permissions | jq '.data["/"]["Permissions.Modify"]')"
expect "VMs in 7000-7999" '[]' \
  "$(pve 'cluster/resources?type=vm' | jq -c '[.data[] | select(.vmid >= 7000 and .vmid <= 7999) | .vmid]')"
echo "IP forwarding on the node: confirmed by its administrator, not checked"
# DEVIATION: the page asks for the node's free memory (step 0) but gives no command.
pve nodes/pve/status | jq -r '.data | "node: \(.cpuinfo.cpus) CPUs, memory \(.memory.total/1073741824*10|round/10) GiB, used \(.memory.used/1073741824*10|round/10) GiB"'
exit 0
