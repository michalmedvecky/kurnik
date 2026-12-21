#!/usr/bin/env bash
# install.md step 15: uninstall (the operator said yes, for this machine).
set -u
. ~/kurnik-install/lib.sh; . ~/kurnik-install/pve.sh
cd ~/kurnik-install || exit 1
ID=$(kubectl -n kurnik-system get configmap kurnik-installation -o jsonpath='{.data.id}' 2>/dev/null)
[ -n "$ID" ] || ID=$(cat installation-id 2>/dev/null)
[[ "$ID" =~ ^[a-z0-9]{5}$ ]] || { bad "installation ID" "five characters" "$ID"; exit 1; }
kurnik uninstall --all --token-file token >~/logs/uninstall-dry.log 2>&1 </dev/null; rc=$?          # shows what it would delete; deletes nothing
head -c 4000 ~/logs/uninstall-dry.log; echo
eq "exit code of the look first" 0 "$rc"
if kind get clusters 2>/dev/null | grep -qx kurnik && kubectl get tenant team-a >/dev/null; then ok "the look deleted nothing"; else bad "after the look" "everything still there" "something is gone"; fi
start=$(date +%s)
kurnik uninstall --all --token-file token --yes >~/logs/uninstall.log 2>&1 </dev/null; rc=$?    # deletes; 5 to 10 minutes
echo "took $((($(date +%s)-start)/60)) minutes"; tail -15 ~/logs/uninstall.log | cut -c1-300
if [ $rc != 0 ]; then
  bad "kurnik uninstall" "exit 0" "exit $rc"
  kubectl get tenants,clusters -A 2>&1 | head; kubectl get events -A --field-selector type=Warning --sort-by=.lastTimestamp 2>&1 | tail -8 | cut -c1-300
fi
has "it ends as described" "kurnik is uninstalled" "$(tail -3 ~/logs/uninstall.log)"

echo "--- check"
none() { if [ -z "$2" ]; then ok "$1: nothing left"; else bad "$1" "nothing" "$(echo "$2" | head -10 | tr '\n' ' ')"; fi; }
# An unanswered API would look like "nothing left", so make sure that it answers.
[ -n "$(pve version | jq -r .data.version)" ] || { bad "Proxmox API" "an answer" "none"; exit 1; }
none "kind cluster" "$(kind get clusters 2>/dev/null | grep -x kurnik)"
none "pools" "$(pve pools | jq -r '.data[].poolid' | grep "^kurnik-$ID")"
none "users" "$(pve access/users | jq -r '.data[].userid' | grep "^kurnik-$ID")"
eq "VMs in the block: templates only" "7001 kurnik-ubuntu-2404-kube-v1.36.7" \
  "$(pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid >= 7000 and .vmid <= 7999) | "\(.vmid) \(.name)"')"
none "vnets" "$(pve cluster/sdn/vnets | jq -r '.data[] | select(.zone == "kurnik") | .vnet')"
# DEVIATION: the page says --all deletes these too, but its check does not look at them.
none "groups" "$(pve access/groups | jq -r '.data[].groupid' | grep "^kurnik-$ID")"
none "roles" "$(pve access/roles | jq -r '.data[].roleid' | grep "^kurnik-$ID")"
none "storages" "$(pve storage | jq -r '.data[].storage' | grep "^kurnik-$ID")"
none "volumes of clusters on ci-thin" "$(pve nodes/pve/storage/ci-thin/content | jq -r '.data[] | select(.vmid >= 7100 and .vmid <= 7999) | .volid')"
if pve pools | jq -r '.data[].poolid' | grep -qx kurnik-images; then ok "the template pool stays"; else bad "template pool" kurnik-images "gone"; fi
none "console container" "$(docker ps -aq --filter name=kurnik-console)"
