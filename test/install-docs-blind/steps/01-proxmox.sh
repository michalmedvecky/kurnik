#!/usr/bin/env bash
# install.md step 1: Proxmox is prepared by its administrator; run the check.
set -u
. ~/kurnik-install/lib.sh
[ -s ~/kurnik-install/token ] || { bad "token file" "written by the operator" "missing or empty"; exit 1; }
eq "token file mode" 600 "$(stat -c %a ~/kurnik-install/token)"
# DEVIATION: this check needs curl and jq, which the page installs only in step 2.
for t in curl jq; do command -v $t >/dev/null || { echo "note: $t is missing here, installed early"
  run apt-early sudo sh -c "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y $t" || exit 1; }; done

cd ~/kurnik-install || exit 1
cat > pve.sh <<'EOF'
PVE=https://192.0.2.10:8006
pve() {
  curl -fsSk -K <(printf 'header = "Authorization: PVEAPIToken=%s"\n' "$(cat ~/kurnik-install/token)") \
    "$PVE/api2/json/$1"
}
EOF
. ./pve.sh            # again in every new shell
v=$(pve version | jq -r .data.version)
[ -n "$v" ] || { bad "Proxmox API" "a version" "no answer"; exit 1; }
if [ "$(printf '%s\n9.2\n' "$v" | sort -V | head -1)" = 9.2 ]; then ok "Proxmox VE $v is 9.2 or later"; else bad "Proxmox version" "9.2 or later" "$v"; fi
fw=$(pve cluster/firewall/options | jq -c '.data | {enable, policy_in}'); echo "firewall: $fw"
eq "datacenter firewall on" 1 "$(jq -r .enable <<<"$fw")"
eq "input policy as agreed" ACCEPT "$(jq -r .policy_in <<<"$fw")"
eq "SDN zone kurnik applied" simple "$(pve 'cluster/sdn/zones?running=1' | jq -r '.data[] | select(.zone == "kurnik") | .type')"
has "ci-thin contains images" images "$(pve storage/ci-thin | jq -r .data.content)"
imp=$(pve nodes/pve/storage | jq -r '.data[] | select(.content | test("import")) | .storage'); echo "import storages:" $imp
if grep -qx local <<<"$imp"; then ok "local has content Import"; else bad "import storages" local "$imp"; fi
eq "Permissions.Modify on /" 1 "$(pve access/permissions | jq '.data["/"]["Permissions.Modify"]')"
eq "VMID block free" '[]' "$(pve 'cluster/resources?type=vm' | jq -c '[.data[] | select(.vmid >= 7000 and .vmid <= 7999) | .vmid]')"

# DEVIATION: item 1 also asks for libpve-access-control 9.2.3, with pveversion on the node; without SSH the API can say it.
p=$(pve nodes/pve/apt/versions | jq -r '.data[] | select(.Package == "libpve-access-control") | .OldVersion')
if [ -n "$p" ] && [ "$(printf '%s\n9.2.3\n' "$p" | sort -V | head -1)" = 9.2.3 ]; then ok "libpve-access-control $p"; else bad "libpve-access-control" "9.2.3 or later" "$p"; fi
pve nodes/pve/status | jq -r '.data | "node: \(.cpuinfo.cpus) CPUs, memory \(.memory.total/1073741824*10|floor/10) GiB, free \(.memory.free/1073741824*10|floor/10) GiB"'
echo "not checked here: IP forwarding on the node (no SSH; confirmed by the administrator)"
