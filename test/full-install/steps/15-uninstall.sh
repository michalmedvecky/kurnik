#!/usr/bin/env bash
# Step 15: uninstall, approved by the operator. DESTRUCTIVE.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
[ -n "$ID" ] || die "no installation ID from step 7"
state() { kubectl get clusters,tenants -A --no-headers -o custom-columns=K:.kind,N:.metadata.name,D:.metadata.deletionTimestamp 2>&1 | sort; pve 'cluster/resources?type=vm' | jq -r '.data[].vmid' | sort; }
before=$(state)
grep -q '^Cluster *web ' <<<"$before" || bad "the look, expected cluster web in the list before it, got '$(head -c 300 <<<"$before")'"
timeout 10m kurnik uninstall --all --token-file token >"$LOGS/uninstall-look.log" 2>&1; rc=$?
echo "--- what it would delete (exit code $rc):"; head -n 45 "$LOGS/uninstall-look.log" | cut -c1-200
if [ $rc -eq 0 ]; then ok "the look exits 0"; else bad "the look without --yes, expected exit code 0, got $rc"; fi
if [ "$before" = "$(state)" ] && kind get clusters 2>/dev/null | grep -qx kurnik; then ok "the look deleted nothing"
else die "the look without --yes, expected no change, got a change of clusters, tenants or VMs"; fi

begin=$SECONDS
timeout 45m kurnik uninstall --all --token-file token --yes >"$LOGS/uninstall.log" 2>&1; rc=$?
echo "--- uninstall took $(((SECONDS - begin) / 60)) minutes, exit code $rc; the end of its output:"
tail -n 12 "$LOGS/uninstall.log" | cut -c1-250
if [ $rc -eq 0 ] && tail -n 3 "$LOGS/uninstall.log" | grep -q 'kurnik is uninstalled'; then ok "kurnik is uninstalled"
else
  bad "uninstall, expected it to end with 'kurnik is uninstalled', got the above"
  kubectl get clusters,tenants -A 2>&1 | head -n 10; operator_log; warnings
fi

if kind get clusters 2>/dev/null | grep -qx kurnik; then bad "kind clusters, expected no kurnik, got one"; else ok "no kind cluster kurnik"; fi
# An empty answer proves something only when the API answered.
none() { # none <what> <path> <jq filter> <grep pattern>
  local d o
  d=$(pve "$2") && jq -e '.data | type == "array"' <<<"$d" >/dev/null || { bad "$1, expected an answer of the API, got an error"; return; }
  o=$(jq -r "$3" <<<"$d") || { bad "$1, expected a list that jq can read, got an error"; return; }
  o=$(grep -- "$4" <<<"$o")
  if [ -z "$o" ]; then ok "$1: nothing"; else bad "$1, expected nothing, got '$(paste -sd' ' <<<"$o" | head -c 500)'"; fi
}
none "pools" pools '.data[].poolid' "^kurnik-$ID"
none "users" access/users '.data[].userid' "^kurnik-$ID"
none "vnets in zone kurnik" cluster/sdn/vnets '.data[] | select(.zone == "kurnik") | .vnet' .
# DEVIATION: also what the text says --all deletes, which the check leaves out.
none "groups" access/groups '.data[].groupid' "^kurnik-$ID"
none "roles" access/roles '.data[].roleid' "^kurnik-$ID"
none "storages" storage '.data[].storage' "^kurnik-$ID"
expect "VMs in 7000-7999 (the template only)" "7001 kurnik-ubuntu-2404-kube-$KUBE" \
  "$(pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid >= 7000 and .vmid <= 7999) | "\(.vmid) \(.name)"')"
echo "--- disks left on ci-thin:"; pve nodes/pve/storage/ci-thin/content | jq -r '.data[].volid'
none "disks of the installation (VMIDs from 7100)" nodes/pve/storage/ci-thin/content '.data[] | select(.vmid >= 7100) | .volid' .
# kurnik writes its rules on the VMs; these two only guard against a return of
# the datacenter-wide ones it once made.
none "firewall groups" cluster/firewall/groups '.data[].group' "^kurnik-$ID"
none "firewall IP sets" cluster/firewall/ipset '.data[].name' "^kurnik-$ID"
expect "template pool stays" kurnik-images "$(pve pools | jq -r '.data[].poolid' | grep -x kurnik-images)"

# The page's last commands: the routes.
sudo systemctl disable --now kurnik-routes.service && sudo rm /etc/systemd/system/kurnik-routes.service
sudo ip route del 198.51.100.0/24; sudo ip route del 203.0.113.0/24
expect "routes through the Proxmox node" "" "$(ip route show via 192.0.2.10)"
exit 0
