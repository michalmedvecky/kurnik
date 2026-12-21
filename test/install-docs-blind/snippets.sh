#!/usr/bin/env bash
# What /nodes/{node}/apt/versions reports for a package with an update that is not installed.
set -u
n() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i "$WORK/id_ed25519" root@192.0.2.10 "$@"; }
n 'apt-cache madison libpve-access-control | head -5
for p in libpve-access-control pve-i18n pve-docs pve-firmware; do
  old=$(apt-cache madison $p | awk "NR==2 {print \$3}"); [ -n "$old" ] || continue
  if apt-get install -yq --allow-downgrades --no-install-recommends $p=$old >/tmp/d.log 2>&1; then echo "downgraded $p to $old"; else echo "$p=$old: $(tail -2 /tmp/d.log | tr "\n" " ")"; fi
done
dpkg-query -W -f "\${Package} installed \${Version}\n" libpve-access-control pve-i18n pve-docs pve-firmware'
curl -fsSk -H "Authorization: PVEAPIToken=$(cat ~/kurnik-install/token)" https://192.0.2.10:8006/api2/json/nodes/pve/apt/versions |
  jq -c '.data[] | select(.Package | test("^(libpve-access-control|pve-i18n|pve-docs|pve-firmware|proxmox-ve)$")) | {Package, CurrentState, OldVersion, Version}'
