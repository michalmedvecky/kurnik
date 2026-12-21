#!/usr/bin/env bash
# install.md step 8: the first tenant.
set -u
. ~/kurnik-install/lib.sh; . ~/kurnik-install/pve.sh
cd ~/kurnik-install || exit 1     # DEVIATION: the page does not repeat the directory
ID=$(kubectl -n kurnik-system get configmap kurnik-installation -o jsonpath='{.data.id}')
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
kubectl apply -f tenant-a.yaml || exit 1
kubectl wait tenant/team-a --for=condition=Ready --timeout=5m \
  || { bad "tenant team-a" Ready "not Ready in 5m"; kubectl describe tenant team-a | tail -40 | cut -c1-300; exit 1; }
kubectl get tenant team-a
ok "tenant team-a Ready"
has "the row shows the pool" "kurnik-$ID/team-a" "$(kubectl get tenant team-a)"
if pve pools | jq -r '.data[].poolid' | grep -qx "kurnik-$ID/team-a"; then ok "pool on Proxmox"; else bad "pool" "kurnik-$ID/team-a" "$(pve pools | jq -r '.data[].poolid' | tr '\n' ' ')"; fi
users=$(pve access/users | jq -r '.data[].userid')
for u in capmox csi ccm; do has "user _$u" "kurnik-$ID-team-a_$u@" "$users"; done
v=$(pve cluster/sdn/vnets | jq -r '.data[] | select(.zone == "kurnik") | .vnet'); echo "vnets:" $v
eq "vnets in zone kurnik" 1 "$(grep -c . <<<"$v")"
if ping -c 2 198.51.100.1 >/dev/null; then ok "gateway 198.51.100.1 answers"; else bad "ping 198.51.100.1" "an answer" "none"; ip route get 198.51.100.20; fi
