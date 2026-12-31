#!/usr/bin/env bash
# Collects what explains a failed run into $1: the management cluster's
# objects and controller logs, and the Proxmox node's tasks, firewall, SDN
# and journal. Never fails; secrets are not collected.
set -uo pipefail
OUT="${1:?usage: collect.sh DIR}"
WORK="${WORK:-/mnt/kurnik-ci}"
CONTEXT="${CONTEXT:-kind-kurnik}"
mkdir -p "$OUT"
k() { kubectl --context "$CONTEXT" "$@"; }
pve() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 \
  -i "$WORK/id_ed25519" root@192.0.2.10 "$@"; }

{ free -m; uptime; top -bn1 -o %CPU | sed -n 7,20p; } > "$OUT/runner-load.txt" 2>&1
# A volume that a node does not find (#260): is it attached, still pending, or
# did the guest miss it? Before a VM is stopped below.
pve 'for id in $(qm list | awk "\$1 >= 7100 && \$3 == \"running\" {print \$1}"); do
    disks=$(qm pending $id | grep -E "scsi[1-9]") || continue
    echo "== VM $id"; echo "$disks" | cut -c1-160
    timeout 20 qm guest exec $id --timeout 15 -- sh -c "lsblk -dno NAME,SIZE,WWN; dmesg | grep -iE \"scsi|hotplug\" | tail -4" 2>/dev/null |
      perl -MJSON -0777 -ne "print eval { decode_json(\$_)->{q(out-data)} } // qq(no answer from the guest agent\n)" | cut -c1-150
  done' > "$OUT/volumes.txt" 2>&1
# Why a node VM never answered: stop the first running node VM, or of more
# than two (several control-plane nodes) the one started last, and read its
# disk. Safe here because the suite has ended and the run keeps nothing.
# First, before the test's cleanup removes the VM. COLLECT_GUEST=0 leaves the
# VMs alone, for a run that goes on.
[ "${COLLECT_GUEST:-1}" = 0 ] || pve 'ids=$(qm list | awk "\$1 >= 7100 && \$3 == \"running\" {print \$1}"); id=$(echo "$ids" | head -1)
  [ "$(echo "$ids" | wc -l)" -le 2 ] || id=$(for i in $ids; do echo "$(qm status $i --verbose | sed -n "s/^uptime: //p") $i"; done | sort -n | awk "NR == 1 {print \$2}")
  [ -n "$id" ] || exit 0
  echo "== VM $id: $(qm status $id --verbose | grep -E "^(uptime|qmpstatus)" | tr "\n" " ")"; qm stop "$id" --timeout 30 >/dev/null 2>&1
  disk=$(qm config "$id" | sed -n "s/^scsi0: \([^,]*\).*/\1/p"); path=$(pvesm path "$disk")
  lvchange -ay -K "$path" 2>/dev/null; loop=$(losetup -fPr --show "$path"); sleep 2
  mkdir -p /mnt/guest; part=$(blkid -t LABEL=ROOT -o device "$loop"p*)  # Flatcar; Ubuntu has it first
  mount -o ro,noload "${part:-${loop}p1}" /mnt/guest || { lsblk "$loop"; exit 0; }
  echo "== pauses of 15s or more in the boot"
  journalctl -D /mnt/guest/var/log/journal -b 0 -o short-unix --no-pager 2>/dev/null |
    awk "{t=int(\$1); if (p && t-p >= 15) print t-p \"s before: \" substr(\$0, 1, 160); p=t}" | head -12
  echo "== journal tail"; journalctl -D /mnt/guest/var/log/journal --no-pager 2>&1 | tail -5 | cut -c1-200
  echo "== cloud-init-output.log"; tail -8 /mnt/guest/var/log/cloud-init-output.log 2>&1
  echo "== kubeadm (Flatcar)"; journalctl -D /mnt/guest/var/log/journal --no-pager -o cat -u kubeadm 2>&1 | tail -15 | cut -c1-300
  echo "== restore of etcd"; tail -12 /mnt/guest/var/log/kurnik-etcd-restore.log 2>/dev/null | cut -c1-300
  echo "== failed or erroring"; journalctl -D /mnt/guest/var/log/journal --no-pager -p err 2>&1 | tail -8
  echo "== boots"; journalctl -D /mnt/guest/var/log/journal --list-boots --no-pager 2>&1 | tail -3
  echo "== qemu-guest-agent"; journalctl -D /mnt/guest/var/log/journal --no-pager -u qemu-guest-agent 2>&1 | tail -5
  umount /mnt/guest; losetup -d "$loop"' > "$OUT/guest.txt" 2>&1
docker logs pve > "$OUT/pve-container.log" 2>&1
docker logs kurnik-idp > "$OUT/idp.log" 2>&1
{ docker logs kurnik-s3; docker logs kurnik-s3-tls; } > "$OUT/s3.log" 2>&1
k get proxmoxenvironments,tenants,clusters,machines,proxmoxmachines,kubeadmcontrolplanes,machinedeployments \
  -A -o wide > "$OUT/objects.txt" 2>&1
k get proxmoxenvironments,tenants,clusters,machines,proxmoxmachines -A -o yaml > "$OUT/objects.yaml" 2>&1
k get events -A --sort-by=.lastTimestamp > "$OUT/events.txt" 2>&1
k get pods -A -o wide > "$OUT/pods.txt" 2>&1
# Hosted control planes: objects, and the logs of their pods.
k get kamajicontrolplanes,tenantcontrolplanes,datastores.kamaji.clastix.io,networkpolicies -A -o yaml > "$OUT/hosted.yaml" 2>&1
k get pods -A -l kamaji.clastix.io/name -o custom-columns=:.metadata.namespace,:.metadata.name --no-headers 2>/dev/null |
  while read -r ns pod; do
    k -n "$ns" logs "$pod" --all-containers --tail=500 > "$OUT/log-$ns-$pod.txt" 2>&1
  done
for ns in kurnik-system capi-system capmox-system capi-kubeadm-bootstrap-system capi-kubeadm-control-plane-system \
  caaph-system capi-ipam-in-cluster-system kamaji-system kurnik-monitoring; do
  for d in $(k -n "$ns" get deploy -o name 2>/dev/null); do
    k -n "$ns" logs "$d" --all-containers --tail=3000 > "$OUT/log-$ns-${d#*/}.txt" 2>&1
  done
  # Also from the node, with the containers that have exited: after a restore the
  # test's directory with the cluster's CA is gone, and kubectl logs fails.
  docker exec "${CONTEXT#kind-}-control-plane" sh -c 'for c in $(crictl ps -a -q --namespace "^$1$"); do
      echo "== $(crictl ps -a --id "$c" | tail -n 1)"; crictl logs --timestamps --tail 1500 "$c" 2>&1
    done' sh "$ns" > "$OUT/node-log-$ns.txt" 2>&1
done
pve 'pvesh get /cluster/tasks --output-format json-pretty' > "$OUT/pve-tasks.json" 2>&1
pve 'qm list; pvesm status; pvesh get /cluster/resources --output-format json-pretty' > "$OUT/pve-resources.txt" 2>&1
pve 'cat /etc/pve/firewall/cluster.fw /etc/pve/firewall/*.fw; cat /etc/pve/sdn/*.cfg; ip -br a; ip r' \
  > "$OUT/pve-network.txt" 2>&1
pve 'free -m; journalctl -b --no-pager -n 3000' > "$OUT/pve-journal.txt" 2>&1
# Where the time went: when the objects were made, and Proxmox's tasks.
{
  k get tenants,clusters,machines -A --no-headers \
    -o custom-columns=KIND:.kind,NAME:.metadata.name,CREATED:.metadata.creationTimestamp 2>&1
  python3 -I -c '
import json, sys, time
try:
    tasks = json.load(open(sys.argv[1]))
except ValueError:
    sys.exit("no Proxmox task list")
for t in sorted(tasks, key=lambda t: t["starttime"])[-20:]:
    end = t.get("endtime")
    took = "%ds" % (end - t["starttime"]) if end else "running"
    print(time.strftime("%H:%M:%S", time.gmtime(t["starttime"])), t["type"], t.get("id", ""), took, t.get("status", ""))
' "$OUT/pve-tasks.json"
} > "$OUT/timing.txt" 2>&1
# Why a machine has no node: what the objects and the providers say.
{
  k get kubeadmcontrolplanes,machinedeployments,machines,kubeadmconfigs,proxmoxmachines -A -o json 2>&1 | python3 -I -c '
import json, sys
for o in json.load(sys.stdin)["items"]:
    bad = [c for c in o.get("status", {}).get("conditions", []) if c["status"] != "True" and c.get("message")]
    if bad:
        print(o["kind"], o["metadata"]["name"])
    for c in bad:
        print("  %s %s: %s" % (c["type"], c.get("reason", ""), " ".join(c["message"].split())[:300]))
' 2>&1 | head -45
  for ns in capmox capi-kubeadm-bootstrap capi-kubeadm-control-plane capi; do
    echo "== $ns"
    grep -hE '^E[0-9]|error|Error' "$OUT"/log-$ns-system-*.txt 2>/dev/null | cut -d' ' -f5- | cut -c1-180 | sort | uniq -c | sort -rn | head -2
  done
} > "$OUT/machines.txt" 2>&1
# A short summary, for readers who see only the run's annotations.
{
  k get clusters,machines,proxmoxmachines -A --no-headers 2>&1 | cut -c1-150
  k get machines -A -o jsonpath='{range .items[*]}{.metadata.name}: {range .status.conditions[?(@.status!="True")]}{.type} {.reason} {.message}; {end}{"\n"}{end}' 2>&1 | cut -c1-300
  k get events -A --field-selector type=Warning --sort-by=.lastTimestamp 2>&1 | tail -8 | cut -c1-250
  k get events -A --field-selector reason=FirewallFailed -o jsonpath='{range .items[*]}{.message}{"\n"}{end}' 2>&1 | tail -3 | cut -c1-600
  k -n kurnik-system logs deploy/kurnik-controller-manager --tail=3000 2>&1 | grep -i "firewall" | tail -4 | cut -c1-400
  pve 'exec 2> >(grep -v uninitialized >&2)
    qm list; free -m | head -2
    for id in $(qm list | awk "\$1 >= 7100 && \$3 == \"running\" {print \$1}"); do
      echo "VM $id: $(qm status $id --verbose | grep -E "^(cpu|uptime|qmpstatus|agent)" | tr "\n" " ")"
      echo "  $(qm config $id | grep -E "^(cpu|cores|agent|boot|ide[02]|scsi0|net0|args):" | tr "\n" " " | cut -c1-300)"
    done' 2>&1
  sed -n 2,7p "$OUT/runner-load.txt" | cut -c1-120
  pve 'uptime; top -bn1 -o %CPU | sed -n 8,12p' 2>&1 | cut -c1-120
  grep -hiE "error|fail" "$OUT"/log-capmox-system-*.txt 2>/dev/null | tail -5 | cut -c1-250
} > "$OUT/summary.txt"
exit 0
