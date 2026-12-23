#!/usr/bin/env bash
# Step 14: tenant team-b, cluster shop, and the isolation checks.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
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
cat > cluster-b.yaml <<EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: shop
  namespace: tenant-team-b
spec:
  topology:
    classRef: { name: $CLASS, namespace: kurnik-system }
    version: $KUBE
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: 1 }
EOF
kubectl apply -f tenant-b.yaml || skip "kubectl apply of tenant-b.yaml"
if ! kubectl wait tenant/team-b --for=condition=Ready --timeout=5m; then
  kubectl describe tenant team-b | tail -n 30 | cut -c1-250; operator_log
  skip "tenant team-b, expected Ready within 5 minutes"
fi
ok "tenant team-b Ready"
kubectl apply -f cluster-b.yaml || skip "kubectl apply of cluster-b.yaml"
if kubectl -n tenant-team-b wait cluster/shop --for=condition=Available --timeout=30m; then ok "cluster shop Available after $((SECONDS / 60)) minutes"
else bad "cluster shop, expected Available within 30 minutes"; cluster_diag shop team-b; fi
kubectl get tenants; kubectl get clusters -A
kubectl -n tenant-team-b get secret shop-kubeconfig -o jsonpath='{.data.value}' | (umask 077; base64 -d > shop.kubeconfig)
KUBECONFIG=shop.kubeconfig timeout 90 kubectl get nodes
expect "nodes of shop Ready" "2 of 2" \
  "$(KUBECONFIG=shop.kubeconfig timeout 90 kubectl get nodes --no-headers | awk '$2 == "Ready" { r++ } END { print r + 0 " of " NR }')"

# On a busy machine a cluster's API may be silent for a moment while another
# cluster starts; the probes below need both.
for c in web shop; do
  answers() { KUBECONFIG=$c.kubeconfig timeout 20 kubectl get --raw /readyz >/dev/null 2>&1; }
  if until_ok 300 answers; then echo "the API of $c answers, waited $WAITED s"; else bad "the API of $c, expected an answer within 5 minutes"; fi
done
# The positive control, then the block. A probe is tried again only when it
# printed nothing useful (an image pull, or output lost by `kubectl run -i`).
probe() { # probe <kubeconfig> <pattern the output must hold to count> <command...>
  local kc=$1 pat=$2 i o=; shift 2
  for i in 1 2 3 4; do
    o=$(KUBECONFIG=$kc timeout 180 kubectl run "probe-$i" --rm -i --restart=Never --image=busybox:1.37 -- "$@" 2>&1 </dev/null)
    grep -qE "$pat" <<<"$o" && break
    KUBECONFIG=$kc timeout 60 kubectl delete pod "probe-$i" --ignore-not-found --wait=false >/dev/null 2>&1
    [ "$i" = 4 ] || sleep 15
  done
  printf '%s\n' "$o"
}
o=$(probe web.kubeconfig 'hello from kurnik' wget -T 5 -qO- http://198.51.100.200/)
if grep -q 'hello from kurnik' <<<"$o"; then ok "positive control, from team-a's cluster:"; CONTROL=1
else bad "positive control, expected 'hello from kurnik, ...', got:"; CONTROL=0; fi
head -n 5 <<<"$o" | cut -c1-250
o=$(probe shop.kubeconfig 'BLOCKED|hello from kurnik' \
  sh -c 'wget -T 5 -qO- http://198.51.100.200/ || echo BLOCKED; wget -T 5 -S -qO- http://example.com/ 2>&1 | head -1')
echo "from team-b's cluster:"; head -n 8 <<<"$o" | cut -c1-250
if grep -q 'hello from kurnik' <<<"$o"; then bad "network block, expected BLOCKED, got team-a's app"
elif grep -q BLOCKED <<<"$o" && [ "$CONTROL" = 1 ]; then ok "network block: BLOCKED"
elif grep -q BLOCKED <<<"$o"; then bad "network block, expected BLOCKED with a working positive control, got BLOCKED without one: it proves nothing"
else bad "network block, expected BLOCKED, got the output above"; fi
if grep -q 'HTTP/1.1 ' <<<"$o"; then ok "the internet answers team-b"; else bad "internet from team-b, expected an HTTP/1.1 status line, got the output above"; fi
for t in team-a team-b; do
  expect "Isolated of $t" True "$(kubectl get tenant $t -o jsonpath='{.status.conditions[?(@.type=="Isolated")].status}')"
done

o=$(kubectl get clusters -n tenant-team-b --as someone --as-group team-b-admins 2>&1)
if grep -q '^shop ' <<<"$o"; then ok "team-b's owner lists shop"; else bad "clusters of team-b as its owner, expected shop, got '$o'"; fi
forbidden() { # forbidden <what> <command...>
  local what=$1 o rc; shift
  o=$("$@" 2>&1); rc=$?
  if [ $rc -ne 0 ] && grep -q Forbidden <<<"$o"; then ok "$what: $(head -c 250 <<<"$o")"
  else bad "$what, expected Forbidden, got '$(head -c 250 <<<"$o")'"; fi
}
forbidden "team-a's clusters" kubectl get clusters -n tenant-team-a --as someone --as-group team-b-admins
forbidden "tenant team-a" kubectl get tenant team-a --as someone --as-group team-b-admins
forbidden "team-a's metrics" kubectl get --raw '/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up' \
  --as someone --as-group team-b-admins
expect "pool of team-b" "kurnik-$ID/team-b" "$(pve pools | jq -r '.data[].poolid' | grep -x "kurnik-$ID/team-b")"
expect "number of users kurnik-$ID-team-b_*" 3 "$(pve access/users | jq -r '.data[].userid' | grep -c "^kurnik-$ID-team-b_")"
# DEVIATION: the page says these users' permissions cover only that pool, without a command.
echo "ACL entries of team-b's users and tokens (not asserted):"
pve access/acl | jq -r --arg u "kurnik-$ID-team-b_" '.data[] | select(.ugid | startswith($u)) | "\(.path) \(.ugid) \(.roleid)"' | sort | head -n 20
# All of the page's machines at once, at the class's default sizes.
expect "node VMs of both clusters, running: vCPUs and GiB" "2/4 2/4 4/8 4/8 4/8" \
  "$(pve 'cluster/resources?type=vm' | jq -r --arg p "kurnik-$ID/team-" '[.data[] | select((.pool // "") | startswith($p)) | select(.status == "running") | "\(.maxcpu)/\(.maxmem / 1073741824)"] | sort | join(" ")')"
KUBECONFIG=web.kubeconfig kubectl get nodes -o custom-columns=N:.metadata.name,CPU:.status.capacity.cpu,MEM:.status.capacity.memory,ALLOC:.status.allocatable.memory
kubectl get tenants -o json | jq -c '.items[] | [.metadata.name, .status.usage.reserved]'
exit 0
