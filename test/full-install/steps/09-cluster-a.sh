#!/usr/bin/env bash
# Step 9: cluster web.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
[ "$(kubectl get tenant team-a -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True ] ||
  skip "tenant team-a is not Ready"
cat > cluster-a.yaml <<EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: web
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: $CLASS, namespace: kurnik-system }
    version: $KUBE
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: $WEB_WORKERS }
EOF
out=$(kubectl apply -f cluster-a.yaml 2>&1); rc=$?; echo "$out"
[ $rc = 0 ] || skip "kubectl apply of cluster-a.yaml"
if grep -q '^Warning: .*Cluster "web" reserves ' <<<"$out"; then ok "apply warns what the cluster reserves"
else bad "kubectl apply, expected a warning with what the cluster reserves, got none"; fi
logged describe-web clusterctl describe cluster web -n tenant-team-a

if kubectl -n tenant-team-a wait cluster/web --for=condition=Available --timeout=30m; then
  ok "cluster web Available after $((SECONDS / 60)) minutes"
else bad "cluster web, expected Available within 30 minutes"; cluster_diag web team-a; fi
kubectl -n tenant-team-a get cluster web
expect "phase of web" Provisioned "$(kubectl -n tenant-team-a get cluster web -o jsonpath='{.status.phase}')"
kubectl -n tenant-team-a get machines
expect "machines Running on $KUBE" "$WEB_NODES" \
  "$(kubectl -n tenant-team-a get machines -o json | jq '[.items[] | select(.status.phase == "Running" and .spec.version == "'"$KUBE"'")] | length')"
vms=$(pve 'cluster/resources?type=vm')
expect "VMs in the pool kurnik-$ID/team-a" "$WEB_NODES" "$(jq --arg p "kurnik-$ID/team-a" '[.data[] | select(.pool == $p)] | length' <<<"$vms")"
expect "volume owner VM" "kurnik-$ID/volume_owners stopped" \
  "$(jq -r --arg n "kurnik-$ID-team-a-web-volumes" '.data[] | select(.name == $n) | "\(.pool) \(.status)"' <<<"$vms")"
exit 0
