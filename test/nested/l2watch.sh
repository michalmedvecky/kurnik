#!/usr/bin/env bash
# Spike: prints each change in who answers for the test's LoadBalancer
# addresses: the router's neighbour table, and Cilium on the worker.
WORK="${WORK:-/mnt/kurnik-ci}"
last=""
while sleep 4; do
  now="$(timeout 25 ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -i "$WORK/id_ed25519" root@192.0.2.10 '
    ip neigh | grep -E "198\.51\.100\.(20|2[0-9][0-9]) " | awk "{print \$1, \$NF}" | tr "\n" ";"
    id=$(qm list 2>/dev/null | awk "/pool-1/ && /running/ {print \$1; exit}"); [ -n "$id" ] || exit 0
    qm guest exec $id --timeout 15 -- bash -c "export PATH=\$PATH:/opt/bin; c=\$(crictl ps -q --name ^cilium-agent\$ | head -1); echo agent \${c:0:6} \$(crictl inspect \$c 2>/dev/null | grep -m1 \\\"attempt\\\"); timeout 5 crictl exec \$c cilium-dbg shell -- db/show l2-announce 2>&1 | tail -n +2 | cut -c1-60; echo map; crictl exec \$c bpftool map dump name cilium_l2_respo 2>&1 | grep -c key" |
      python3 -c "import json,sys; d=json.load(sys.stdin); print(\" \".join((d.get(\"out-data\") or \"\").split()), d.get(\"err-data\") or \"\")"' 2>/dev/null)"
  short="$(echo "$now" | tr '\n' ' ' | sed 's/REACHABLE\|STALE\|DELAY\|PROBE/ok/g')"
  [ "$short" = "$last" ] || echo "$(date -u +%T) $(echo "$now" | tr '\n' ' ' | cut -c1-260)"
  last="$short"
done
