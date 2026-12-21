#!/usr/bin/env bash
# install.md step 14: a second tenant, and isolation.
set -u
. ~/kurnik-install/lib.sh; . ~/kurnik-install/pve.sh
cd ~/kurnik-install || exit 1
umask 077
ID=$(kubectl -n kurnik-system get configmap kurnik-installation -o jsonpath='{.data.id}')
cat > tenant-b.yaml <<'EOF'
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata:
  name: team-b
spec:
  environmentName: lab
  quota: { vcpus: 16, memoryGiB: 32, diskGiB: 250, clusters: 1 }
  network:
    subnets:
    - cidr: 203.0.113.0/24
      gateway: 203.0.113.1
      addresses: [203.0.113.20-203.0.113.99]
      loadBalancerAddresses: [203.0.113.200-203.0.113.219]
    snat: true
  storage: [ci-thin]
  owners: [group:team-b-admins]
EOF
cat > cluster-b.yaml <<'EOF'
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: shop
  namespace: tenant-team-b
spec:
  topology:
    classRef: { name: standard-v0.3.0, namespace: kurnik-system }
    version: v1.36.7
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: 1 }
EOF
echo "    variables: $(jq -c . size-variables.json)" >> cluster-b.yaml   # DEVIATION: 3 GiB per VM, see step 9
kubectl apply -f tenant-b.yaml || exit 1
kubectl wait tenant/team-b --for=condition=Ready --timeout=5m \
  || { bad "tenant team-b" Ready "not in 5m"; kubectl describe tenant team-b | tail -30 | cut -c1-300; exit 1; }
kubectl apply -f cluster-b.yaml || exit 1
start=$(date +%s)
if ! kubectl -n tenant-team-b wait cluster/shop --for=condition=Available --timeout=30m; then
  bad "cluster shop" "Available in 30m" "not yet"; diag_cluster team-b shop
  kubectl -n tenant-team-b wait cluster/shop --for=condition=Available --timeout=15m || { diag_cluster team-b shop; exit 1; }   # DEVIATION: one more wait
fi
echo "waited $((($(date +%s)-start)/60)) minutes"
kubectl -n tenant-team-b get secret shop-kubeconfig -o jsonpath='{.data.value}' | base64 -d > shop.kubeconfig
KUBECONFIG=shop.kubeconfig kubectl get nodes                  # 2 nodes Ready
eq "shop nodes Ready" 2 "$(KUBECONFIG=shop.kubeconfig kubectl get nodes --no-headers | awk '$2 == "Ready"' | wc -l)"

echo "--- network"   # DEVIATION: </dev/null on both, there is no terminal here
a=$(KUBECONFIG=web.kubeconfig kubectl run probe --rm -i --restart=Never --image=busybox:1.37 -- \
  wget -T 5 -qO- http://198.51.100.200/ 2>&1 </dev/null); echo "$a"
has "positive control: team-a's own pod reaches the app" "hello from kurnik" "$a"
b=$(KUBECONFIG=shop.kubeconfig kubectl run probe --rm -i --restart=Never --image=busybox:1.37 -- \
  sh -c 'wget -T 5 -qO- http://198.51.100.200/ || echo BLOCKED; wget -T 5 -S -qO- http://example.com/ 2>&1 | head -1' 2>&1 </dev/null); echo "$b"
has "team-b's pod is blocked" BLOCKED "$b"
case "$b" in *"hello from kurnik"*) bad "isolation" "no answer from team-a's app" "it answered";; esac
has "team-b's pod reaches the internet" "HTTP/1.1" "$b"
for t in team-a team-b; do
  eq "$t Isolated" True "$(kubectl get tenant $t -o jsonpath='{.status.conditions[?(@.type=="Isolated")].status}')"
done

echo "--- API"
r=$(kubectl get clusters -n tenant-team-b --as someone --as-group team-b-admins 2>&1); echo "$r"; has "team-b-admins list shop" shop "$r"
r=$(kubectl get clusters -n tenant-team-a --as someone --as-group team-b-admins 2>&1); echo "$r"; has "clusters of team-a" Forbidden "$r"
r=$(kubectl get tenant team-a --as someone --as-group team-b-admins 2>&1); echo "$r"; has "tenant team-a" Forbidden "$r"
r=$(kubectl get --raw '/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up' \
  --as someone --as-group team-b-admins 2>&1 | head -c 300); echo "$r"; has "metrics of team-a" Forbidden "$r"

echo "--- Proxmox"
if pve pools | jq -r '.data[].poolid' | grep -qx "kurnik-$ID/team-b"; then ok "pool of team-b"; else bad "pool" "kurnik-$ID/team-b" "not listed"; fi
eq "users of team-b" 3 "$(pve access/users | jq -r '.data[].userid' | grep -c "^kurnik-$ID-team-b_")"
paths=$(pve access/acl | jq -r --arg p "kurnik-$ID-team-b_" '.data[] | select(.ugid | startswith($p)) | .path' | sort -u); echo "their own grants are on:" $paths
kubectl get clusters -A; kubectl get tenants
