#!/usr/bin/env bash
# Step 8: tenant team-a.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
cat > tenant-a.yaml <<'EOF'
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata:
  name: team-a
spec:
  environmentName: lab
  quota: { vcpus: 24, memoryGiB: 48, diskGiB: 400, clusters: 2 }
  network:
    subnets:
    - cidr: 198.51.100.0/24
      gateway: 198.51.100.1
      addresses: [198.51.100.20-198.51.100.99]
      loadBalancerAddresses: [198.51.100.200-198.51.100.219]
    snat: true
  storage: [ci-thin]
  owners: [group:team-a-admins]
EOF
kubectl apply -f tenant-a.yaml || skip "kubectl apply of tenant-a.yaml"
if kubectl wait tenant/team-a --for=condition=Ready --timeout=5m; then ok "tenant team-a Ready after $SECONDS s"
else
  bad "tenant team-a, expected Ready within 5 minutes"
  kubectl describe tenant team-a | tail -n 40 | cut -c1-250; operator_log
fi
row=$(kubectl get tenant team-a); echo "$row"
if grep -q "kurnik-$ID/team-a" <<<"$row"; then ok "the row shows the pool"; else bad "row of the tenant, expected the pool kurnik-$ID/team-a, got the above"; fi
# DEVIATION: the page names these objects without commands; the queries are those of step 15.
expect "pool on Proxmox" "kurnik-$ID/team-a" "$(pve pools | jq -r '.data[].poolid' | grep -x "kurnik-$ID/team-a")"
expect "users on Proxmox" "kurnik-$ID-team-a_capmox@pve kurnik-$ID-team-a_ccm@pve kurnik-$ID-team-a_csi@pve" \
  "$(pve access/users | jq -r '.data[].userid' | grep "^kurnik-$ID-team-a_" | sort | paste -sd' ')"
v=$(pve cluster/sdn/vnets | jq -r '.data[] | select(.zone == "kurnik") | .vnet')
if [ -n "$v" ] && grep -qw -- "$(head -n 1 <<<"$v")" <<<"$row"; then ok "vnet in zone kurnik, also in the row: $v"
else bad "vnet, expected one in zone kurnik that the row shows, got '$v'"; fi
if ping -c 2 198.51.100.1 >"$LOGS/ping-a.log" 2>&1; then ok "gateway 198.51.100.1 answers ping"
else bad "ping of 198.51.100.1, expected answers, got: $(tail -n 2 "$LOGS/ping-a.log" | paste -sd' ')"; fi
exit 0
