#!/usr/bin/env bash
# S4: cluster-autoscaler with the Cluster API provider, in the management
# cluster, scales a node pool from zero and back.
set -uo pipefail
. "$(dirname "$0")/lib.sh"
NS=tenant-s4
CA_IMAGE=registry.k8s.io/autoscaling/cluster-autoscaler:v1.36.2
fail() { note "STOP  $*"; diag; exit 1; }
diag() {
  show k -n $NS get clusters,machinedeployments,machines -o wide
  show w get nodes -o wide
  show w get pods -A -o wide
  show k -n $NS logs deploy/autoscaler --tail=40
}
w() { kubectl --kubeconfig "$WORK/s4.kubeconfig" "$@"; }
replicas() { k -n $NS get machinedeployment -l "topology.cluster.x-k8s.io/deployment-name=$1" -o jsonpath='{.items[0].spec.replicas}'; }
is() { [ "$("${@:2}")" = "$1" ]; }
ready_nodes() { w get nodes --no-headers 2>/dev/null | grep -c ' Ready '; }
ca_events() { k -n $NS logs deploy/autoscaler --tail=-1 | grep -E "$1" | tail -"${2:-6}"; }

cluster() { # annotations-for-burst base-pool-lines
  k apply -f - <<EOT
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: s4, namespace: $NS}
spec:
  topology:
    classRef: {name: standard-v0.3.0, namespace: kurnik-system}
    version: v1.36.7
    controlPlane: {replicas: 1}
    variables:
    - {name: controlPlaneSize, value: {vcpus: 2, memoryGiB: 3, diskGiB: 20}}
    - {name: workerSize, value: {vcpus: 2, memoryGiB: 2, diskGiB: 20}}
    workers:
      machineDeployments:
$2
      - class: worker
        name: burst
        metadata:
          annotations:
            cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size: "0"
            cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size: "2"
$1
EOT
}
CAPACITY='            capacity.cluster-autoscaler.kubernetes.io/cpu: "2"
            capacity.cluster-autoscaler.kubernetes.io/memory: "2G"'
BASE='      - {class: worker, name: base, replicas: 1}'

# Quota for exactly the maximum and one machine of surge per pool:
# (2+2) + (2+2) + (4+2) vCPUs, (3+3) + (2+2) + (4+2) GiB.
tenant s4 '{vcpus: 14, memoryGiB: 16, diskGiB: 140, clusters: 1}' || fail "no tenant"
cluster "" "$BASE" || fail "cluster refused"
[ "$(k -n $NS get cluster s4 -o jsonpath='{.spec.paused}')" != true ] || { sleep 20; [ "$(k -n $NS get cluster s4 -o jsonpath='{.spec.paused}')" != true ] || fail "over the quota"; }
until_ok 1200 "control plane answers" sh -c "kubectl --context kind-kurnik -n $NS get secret s4-kubeconfig -o jsonpath='{.data.value}' | base64 -d > $WORK/s4.kubeconfig && kubectl --kubeconfig $WORK/s4.kubeconfig get nodes | grep -q ' Ready '" || fail "no control plane"
until_ok 900 "control plane and base node Ready" sh -c "[ \$(kubectl --kubeconfig $WORK/s4.kubeconfig get nodes --no-headers | grep -c ' Ready ') = 2 ]" || fail "no base node"
note "burst replicas with no replicas in the Cluster: '$(replicas burst)' (want 0)"
note "reserved: $(k -n $NS get cluster s4 -o jsonpath='{.metadata.annotations}' | tr ',' '\n' | grep -i reserv)"

k apply -f - <<EOT || fail "autoscaler refused"
apiVersion: v1
kind: ServiceAccount
metadata: {name: autoscaler, namespace: $NS}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: autoscaler, namespace: $NS}
rules:
- apiGroups: [cluster.x-k8s.io]
  resources: [machinedeployments, machinesets, machinepools, machines]
  verbs: [get, list, watch, update, patch]
- apiGroups: [cluster.x-k8s.io]
  resources: [machinedeployments/scale, machinesets/scale, machinepools/scale]
  verbs: [get, update, patch]
- apiGroups: [infrastructure.cluster.x-k8s.io]
  resources: [proxmoxmachinetemplates]
  verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: autoscaler, namespace: $NS}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: autoscaler}
subjects: [{kind: ServiceAccount, name: autoscaler, namespace: $NS}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: autoscaler, namespace: $NS}
spec:
  selector: {matchLabels: {app: autoscaler}}
  template:
    metadata: {labels: {app: autoscaler}}
    spec:
      serviceAccountName: autoscaler
      containers:
      - name: autoscaler
        image: $CA_IMAGE
        command: [/cluster-autoscaler]
        args:
        - --cloud-provider=clusterapi
        - --kubeconfig=/workload/value
        - --clusterapi-cloud-config-authoritative
        - --node-group-auto-discovery=clusterapi:namespace=$NS,clusterName=s4
        - --scan-interval=10s
        - --scale-down-delay-after-add=1m
        - --scale-down-unneeded-time=1m
        - --v=2
        resources: {requests: {cpu: 20m, memory: 64Mi}}
        volumeMounts: [{name: workload, mountPath: /workload, readOnly: true}]
      volumes: [{name: workload, secret: {secretName: s4-kubeconfig}}]
EOT
k -n $NS rollout status deploy/autoscaler --timeout=4m || fail "autoscaler does not run"

# Three pods that need 1.2 vCPUs each: one fits on the base node, two need burst.
# The API address is away for some seconds while kube-vip's pod is made again
# after the first control plane node is up: try until it is accepted.
cat > /tmp/load.yaml <<EOT
apiVersion: apps/v1
kind: Deployment
metadata: {name: load}
spec:
  replicas: 3
  selector: {matchLabels: {app: load}}
  template:
    metadata: {labels: {app: load}}
    spec:
      containers:
      - {name: pause, image: registry.k8s.io/pause:3.10, resources: {requests: {cpu: 1200m}}}
EOT
until_ok 180 "load accepted" w apply -f /tmp/load.yaml || fail "no load"
until_ok 60 "3 load pods" sh -c "[ \$(kubectl --kubeconfig $WORK/s4.kubeconfig get pods -l app=load --no-headers | wc -l) = 3 ]" || { show w describe deploy,rs load; fail "no load pods"; }
sleep 90
show w get pods -l app=load -o wide
note "== A. without capacity annotations: burst has '$(replicas burst)' replicas 90 s after the load"
show ca_events 'burst|NotTriggerScaleUp|no node group|capacity|error|forbidden|Forbidden' 8
show w get events --field-selector reason=NotTriggerScaleUp -o custom-columns=M:.message --no-headers

note "== B. with capacity annotations"
cluster "$CAPACITY" "$BASE" || fail "annotations refused"
until_ok 300 "burst scaled from zero to 2 (spec)" is 2 replicas burst || fail "no scale up"
until_ok 900 "4 nodes Ready" is 4 ready_nodes || fail "burst nodes do not join"
until_ok 300 "all load pods run" w rollout status deploy/load --timeout=5s || fail "load pods do not run"
show w get pods -l app=load -o wide
show w get nodes

note "== C. the maximum and the quota"
until_ok 60 "a fourth load pod asked for" w scale deploy/load --replicas=4; sleep 60
note "burst has '$(replicas burst)' replicas with a pod more than fits (maximum 2)"
show w get events --field-selector reason=NotTriggerScaleUp -o custom-columns=M:.message --no-headers
out="$(k -n $NS scale machinedeployment -l topology.cluster.x-k8s.io/deployment-name=burst --replicas=3 \
  --as=system:serviceaccount:$NS:autoscaler 2>&1)"; note "autoscaler's account scaling to 3: $out"

note "== D. back to zero"
until_ok 60 "load deleted" w delete deploy/load --ignore-not-found
until_ok 900 "burst scaled to zero (spec)" is 0 replicas burst || show ca_events 'burst|unneeded|cannot be removed|removing' 15
until_ok 600 "2 nodes left" is 2 ready_nodes
until_ok 300 "burst Machines gone" sh -c "! kubectl --context kind-kurnik -n $NS get machines -o name | grep -q burst"
show pve qm list

note "== E. a pool from zero as the only pool"
cluster "$CAPACITY" "" || note "removing the base pool was refused"
until_ok 600 "base node gone or replaced" sh -c "! kubectl --context kind-kurnik -n $NS get machines -o name | grep -q base"
sleep 240
note "burst has '$(replicas burst)' replicas with no load of the user"
show w get pods -A -o wide
show ca_events 'burst|unneeded|cannot be removed|removing|unremovable|pending' 15

note "== autoscaler errors"
show ca_events '^E' 8
show k -n $NS logs deploy/autoscaler --tail=5
note "== the cluster is deleted with its autoscaler running"
t0=$SECONDS; k -n $NS delete cluster s4 --wait=true --timeout=15m && note "ok    cluster deleted in $((SECONDS - t0))s"
note "done"
