#!/usr/bin/env bash
# install.md step 9: the first cluster, with 3 GiB of memory per VM (OPERATOR.md).
set -u
. ~/kurnik-install/lib.sh; . ~/kurnik-install/pve.sh
cd ~/kurnik-install || exit 1
# DEVIATION: no page shows the shape of the variables controlPlaneSize and workerSize. Read it from the
# installed class and build the values: the class's defaults with only the memory changed to 3 GiB.
kubectl -n kurnik-system get clusterclass standard-v0.3.0 -o json > class.json || exit 1
echo "size variables of the class:"
jq -c '.spec.variables[] | select(.name == "controlPlaneSize" or .name == "workerSize") | {name, schema: (.schema.openAPIV3Schema | del(.description))}' class.json | cut -c1-1500
jq '[.spec.variables[] | select(.name == "controlPlaneSize" or .name == "workerSize")
  | .name as $n | .schema.openAPIV3Schema as $s
  | ($s.properties // {}) as $p
  | ([$p | keys[] | select(test("mem"; "i"))][0]) as $m
  | select($m != null)
  # the page: control plane 2 vCPUs / 40 GiB, worker 4 vCPUs / 60 GiB
  | (if $n == "workerSize" then {c: 4, d: 60} else {c: 2, d: 40} end) as $w
  | (($s.required // []) | map(select(. != $m) | . as $k
      | {key: $k, value: ($p[$k].default // (if ($k | test("cpu|core"; "i")) then $w.c elif ($k | test("disk"; "i")) then $w.d else null end))})
      | map(select(.value != null)) | from_entries) as $req
  | ($p[$m]) as $ms
  | (if $ms.type == "integer" or $ms.type == "number"
     then (if ($m | test("mib|mb"; "i")) or (($ms.default // $s.default[$m]? // 0) >= 1024) then 3072 else 3 end)
     else "3Gi" end) as $mem
  | {name: $n, value: ($req + ($s.default // {}) + {($m): $mem})}]' class.json > size-variables.json
echo "using: $(jq -c . size-variables.json)"
eq "both size variables worked out" 2 "$(jq length size-variables.json)"
cat > cluster-a.yaml <<'EOF'
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: web
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: standard-v0.3.0, namespace: kurnik-system }
    version: v1.36.7
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: 2 }
EOF
echo "    variables: $(jq -c . size-variables.json)" >> cluster-a.yaml   # DEVIATION: see above; JSON is valid YAML
kubectl apply -f cluster-a.yaml || { bad "kubectl apply cluster-a.yaml" "accepted" "refused"; exit 1; }
clusterctl describe cluster web -n tenant-team-a 2>&1 | cut -c1-200

echo "--- check"
start=$(date +%s)
if ! kubectl -n tenant-team-a wait cluster/web --for=condition=Available --timeout=30m; then
  bad "cluster web" "Available in 30m" "not yet"; diag_cluster team-a web
  # DEVIATION: one more wait, the machine may just be slow
  kubectl -n tenant-team-a wait cluster/web --for=condition=Available --timeout=15m || { bad "cluster web" "Available in 45m" "not yet"; diag_cluster team-a web; exit 1; }
fi
echo "waited $((($(date +%s)-start)/60)) minutes"
kubectl -n tenant-team-a get cluster web            # AVAILABLE True, PHASE Provisioned
kubectl -n tenant-team-a get machines               # 3 machines Running on v1.36.7
eq "cluster phase" Provisioned "$(kubectl -n tenant-team-a get cluster web -o jsonpath='{.status.phase}')"
eq "cluster Available" True "$(kubectl -n tenant-team-a get cluster web -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')"
eq "machines Running on v1.36.7" 3 "$(kubectl -n tenant-team-a get machines -o json | jq '[.items[] | select(.status.phase == "Running" and .spec.version == "v1.36.7")] | length')"
echo "reserved: $(kubectl get tenant team-a -o jsonpath='{.status.usage.reserved}')"
vms=$(pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid >= 7100 and .vmid <= 7999) | "\(.vmid) \(.name) pool=\(.pool) \(.status) \(.maxmem/1048576) MiB"'); echo "$vms"
eq "running VMs with 3 GiB" 3 "$(grep -c ' running 3072 MiB$' <<<"$vms")"
