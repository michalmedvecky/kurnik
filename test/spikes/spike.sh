#!/usr/bin/env bash
# S6: a hosted control plane (Kamaji) with CAPMOX kubeadm workers, on the
# Cluster API core kurnik pins.
set -uo pipefail
. "$(dirname "$0")/lib.sh"
KAMAJI=26.12.4-edge
KCP_PROVIDER=v0.22.0
CILIUM=1.20.5
NS=s6
LB=192.0.2.50
KIND_IP="$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' kurnik-control-plane)"
w() { kubectl --kubeconfig "$WORK/s6.kubeconfig" "$@"; }
fail() { note "STOP  $*"; diag; exit 1; }
diag() {
  show k -n $NS get clusters,kamajicontrolplanes,machinedeployments,machines,proxmoxmachines,proxmoxclusters -o wide
  show k -n $NS get tenantcontrolplanes,svc,pods -o wide
  show k get pods -n kamaji-system -o wide
  show k -n kamaji-system logs -l app.kubernetes.io/name=kamaji --tail=15
  show k -n kamaji-system logs deploy/capi-kamaji-controller-manager --tail=15
  show k -n capmox-system logs deploy/capmox-controller-manager --tail=10
  show k -n $NS get events --field-selector type=Warning --sort-by=.lastTimestamp
  show w get nodes,pods -A -o wide
}

# kind has no load balancer: give a Service of type LoadBalancer the address
# $2 of this machine, as a load balancer of the management cluster would.
expose() { # service address namespace
  local svc=$1 addr=$2 ns=$3 p np
  sudo ip addr replace "$addr/32" dev kurnikbr0
  for p in $(k -n "$ns" get svc "$svc" -o jsonpath='{.spec.ports[*].port}'); do
    np="$(k -n "$ns" get svc "$svc" -o jsonpath="{.spec.ports[?(@.port==$p)].nodePort}")"
    for chain in PREROUTING OUTPUT; do
      sudo iptables -t nat -C $chain -d "$addr" -p tcp --dport "$p" -j DNAT --to-destination "$KIND_IP:$np" 2>/dev/null ||
        sudo iptables -t nat -I $chain -d "$addr" -p tcp --dport "$p" -j DNAT --to-destination "$KIND_IP:$np"
    done
  done
  k -n "$ns" patch svc "$svc" --subresource=status --type=merge \
    -p "{\"status\":{\"loadBalancer\":{\"ingress\":[{\"ip\":\"$addr\"}]}}}"
}
has_svc() { [ -n "$(k -n "$2" get svc "$1" -o jsonpath='{.spec.ports[0].nodePort}' 2>/dev/null)" ]; }

note "== versions"
note "Kamaji $KAMAJI, control plane provider $KCP_PROVIDER, $(k -n capi-system get deploy capi-controller-manager -o jsonpath='{.spec.template.spec.containers[0].image}')"

git clone -q --depth 1 --branch $KAMAJI https://github.com/clastix/kamaji /tmp/kamaji || fail "no Kamaji source"
helm repo add clastix https://clastix.github.io/charts >/dev/null
( cd /tmp/kamaji/charts/kamaji && helm dependency update >/dev/null ) || fail "chart dependencies"
note "charts: $(ls /tmp/kamaji/charts/kamaji/charts | tr '\n' ' ')"
helm --kube-context kind-kurnik install kamaji /tmp/kamaji/charts/kamaji -n kamaji-system --create-namespace \
  --set image.tag=$KAMAJI --set image.pullPolicy=IfNotPresent --set resources.limits.memory=300Mi --wait --timeout 8m 2>&1 | tail -5
k -n kamaji-system rollout status deploy/kamaji --timeout=3m || fail "Kamaji does not run"
note "ok    Kamaji installed beside kurnik"
show k get datastores
# As kurnik init does: no global Proxmox credentials.
clusterctl init --kubeconfig-context kind-kurnik --control-plane "kamaji:$KCP_PROVIDER" --wait-providers 2>&1 | tail -5
k -n kamaji-system get deploy -o name | grep -q capi-kamaji || k get deploy -A | grep -i kamaji
until_ok 180 "Kamaji's Cluster API provider runs" k -n kamaji-system wait deploy --all --for=condition=Available --timeout=5s || fail "provider"

# The network of a kurnik tenant; the cluster itself is outside kurnik's
# webhooks and operator, which know no hosted class yet.
tenant s6net '{vcpus: 1, memoryGiB: 1, diskGiB: 1, clusters: 1}' || fail "no tenant network"
VNET="$(k get tenant s6net -o jsonpath='{.status.proxmox.vnet}')"
until_ok 180 "vnet $VNET on the node" pve ip link show "$VNET" || fail "no vnet"
k create namespace $NS
k -n $NS create secret generic proxmox --from-literal=url=https://192.0.2.10:8006 --from-literal=insecure=true \
  --from-literal=token="$(cut -d= -f1 "$WORK/token")" --from-literal=secret="$(cut -d= -f2- "$WORK/token")"

T0=$SECONDS
k apply -f - <<EOT || fail "cluster refused"
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: s6, namespace: $NS}
spec:
  clusterNetwork: {pods: {cidrBlocks: [10.244.0.0/16]}, services: {cidrBlocks: [10.96.0.0/16]}}
  controlPlaneRef: {apiGroup: controlplane.cluster.x-k8s.io, kind: KamajiControlPlane, name: s6}
  infrastructureRef: {apiGroup: infrastructure.cluster.x-k8s.io, kind: ProxmoxCluster, name: s6}
---
apiVersion: controlplane.cluster.x-k8s.io/v1alpha2
kind: KamajiControlPlane
metadata: {name: s6, namespace: $NS}
spec:
  dataStoreName: default
  replicas: 2
  version: v1.36.7
  addons:
    coreDNS: {}
    konnectivity: {}
  kubelet: {cgroupfs: systemd, preferredAddressTypes: [InternalIP]}
  network: {serviceType: LoadBalancer}
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
kind: ProxmoxCluster
metadata: {name: s6, namespace: $NS}
spec:
  externalManagedControlPlane: true
  credentialsRef: {name: proxmox}
  allowedNodes: [pve]
  dnsServers: [1.1.1.1]
  ipv4Config: {addresses: [198.51.100.30-198.51.100.39], prefix: 24, gateway: 198.51.100.1}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: MachineDeployment
metadata: {name: s6-workers, namespace: $NS}
spec:
  clusterName: s6
  replicas: 1
  template:
    spec:
      clusterName: s6
      version: v1.36.7
      bootstrap: {configRef: {apiGroup: bootstrap.cluster.x-k8s.io, kind: KubeadmConfigTemplate, name: s6-worker}}
      infrastructureRef: {apiGroup: infrastructure.cluster.x-k8s.io, kind: ProxmoxMachineTemplate, name: s6-worker}
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
kind: ProxmoxMachineTemplate
metadata: {name: s6-worker, namespace: $NS}
spec:
  template:
    spec:
      format: raw
      full: true
      storage: ci-thin
      templateSelector: {matchTags: [kurnik-node-image, kube-v1.36.7]}
      vmIDRange: {start: 7050, end: 7069}
      numCores: 2
      memoryMiB: 3072
      disks: {bootVolume: {disk: scsi0, sizeGb: 20}}
      network: {networkDevices: [{name: net0, bridge: $VNET, model: virtio}]}
---
apiVersion: bootstrap.cluster.x-k8s.io/v1beta2
kind: KubeadmConfigTemplate
metadata: {name: s6-worker, namespace: $NS}
spec:
  template:
    spec:
      preKubeadmCommands:
      - "echo \"KUBELET_EXTRA_ARGS=--node-ip=\$(ip -4 -o route get 192.0.2.1 | sed -n 's/.* src \\\\([0-9.]*\\\\).*/\\\\1/p')\" > /etc/default/kubelet"
      joinConfiguration:
        nodeRegistration:
          kubeletExtraArgs:
          - {name: provider-id, value: "proxmox://'{{ ds.meta_data.instance_id }}'"}
EOT
until_ok 180 "Kamaji made the control plane's Service" has_svc s6 $NS || fail "no Service"
expose s6 $LB $NS
until_ok 300 "control plane Ready" sh -c "[ \"\$(kubectl --context kind-kurnik -n $NS get kamajicontrolplane s6 -o jsonpath='{.status.initialization.controlPlaneInitialized}')\" = true ]" || fail "control plane"
note "control plane initialized $((SECONDS - T0))s after apply"
until_ok 120 "workload API answers" sh -c "kubectl --context kind-kurnik -n $NS get secret s6-kubeconfig -o jsonpath='{.data.value}' | base64 -d > $WORK/s6.kubeconfig && kubectl --kubeconfig $WORK/s6.kubeconfig version" || fail "no API"
note "endpoint: Cluster $(k -n $NS get cluster s6 -o jsonpath='{.spec.controlPlaneEndpoint}') ProxmoxCluster $(k -n $NS get proxmoxcluster s6 -o jsonpath='{.spec.controlPlaneEndpoint}')"
# Konnectivity's port appears on the Service only with the control plane.
expose s6 $LB $NS; show k -n $NS get svc s6
helm --kubeconfig "$WORK/s6.kubeconfig" install cilium cilium --repo https://helm.cilium.io/ --version $CILIUM -n kube-system \
  --set kubeProxyReplacement=true --set k8sServiceHost=$LB --set k8sServicePort=6443 --set operator.replicas=1 \
  --set 'ipam.operator.clusterPoolIPv4PodCIDRList={10.244.0.0/16}' --set l2announcements.enabled=true 2>&1 | tail -2
until_ok 900 "the CAPMOX worker joined and is Ready" sh -c "kubectl --kubeconfig $WORK/s6.kubeconfig get nodes | grep -q ' Ready '" || fail "worker does not join"
note "worker Ready $((SECONDS - T0))s after apply"
show w get nodes -o wide
until_ok 300 "CoreDNS and Konnectivity agents run" w -n kube-system wait pods --all --for=condition=Ready --timeout=10s || show w get pods -A

note "== the API server reaches nodes and pods (Konnectivity)"
w create deployment web --image=nginx:1.29
until_ok 300 "a workload runs" w rollout status deploy/web --timeout=5s
until_ok 60 "kubectl logs" w logs deploy/web
until_ok 60 "kubectl exec" w exec deploy/web -- true
w apply -f https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.8.0/components.yaml >/dev/null
w -n kube-system patch deploy metrics-server --type=json -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]'
until_ok 300 "an aggregated API in the cluster (metrics-server)" w top nodes || show w describe apiservice v1beta1.metrics.k8s.io

note "== no Proxmox credential in the cluster"
show w get secrets -A

note "== what a control plane costs the management cluster"
show docker exec kurnik-control-plane sh -c 'crictl stats -o table | grep -E "CONTAINER|kube-apiserver|kube-controller|kube-scheduler|konnectivity|etcd|kamaji|manager"'
show k -n $NS get pods -o custom-columns='POD:.metadata.name,CONTAINERS:.spec.containers[*].name,CPU:.spec.containers[*].resources.requests.cpu,MEM:.spec.containers[*].resources.requests.memory'

note "== scale the workers, then a version change of the control plane"
k -n $NS scale machinedeployment s6-workers --replicas=2
until_ok 900 "2 workers Ready" sh -c "[ \$(kubectl --kubeconfig $WORK/s6.kubeconfig get nodes --no-headers | grep -c ' Ready ') = 2 ]" || show k -n $NS get machines
( e=0; n=0; while [ ! -f /tmp/stop ]; do n=$((n+1)); kubectl --kubeconfig "$WORK/s6.kubeconfig" --request-timeout=2s get --raw /readyz >/dev/null 2>&1 || e=$((e+1)); sleep 1; done; echo "$e of $n probes failed" > /tmp/probe ) &
k -n $NS patch kamajicontrolplane s6 --type=merge -p '{"spec":{"version":"v1.36.8"}}'
until_ok 600 "control plane at v1.36.8" sh -c "kubectl --kubeconfig $WORK/s6.kubeconfig get --raw /version | grep -q v1.36.8"
sleep 60; touch /tmp/stop; wait; note "API during the change: $(cat /tmp/probe)"

note "== the class hosted: KamajiControlPlaneTemplate in a ClusterClass, no workers"
k apply -f - <<EOT
apiVersion: controlplane.cluster.x-k8s.io/v1alpha2
kind: KamajiControlPlaneTemplate
metadata: {name: hosted-spike, namespace: $NS}
spec:
  template:
    spec:
      dataStoreName: default
      addons: {coreDNS: {}, konnectivity: {}}
      kubelet: {cgroupfs: systemd, preferredAddressTypes: [InternalIP]}
      network: {serviceType: LoadBalancer}
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
kind: ProxmoxClusterTemplate
metadata: {name: hosted-spike, namespace: $NS}
spec:
  template:
    spec:
      externalManagedControlPlane: true
      credentialsRef: {name: proxmox}
      dnsServers: [1.1.1.1]
      ipv4Config: {addresses: [198.51.100.40-198.51.100.49], prefix: 24, gateway: 198.51.100.1}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata: {name: hosted-spike, namespace: $NS}
spec:
  controlPlane:
    templateRef: {apiVersion: controlplane.cluster.x-k8s.io/v1alpha2, kind: KamajiControlPlaneTemplate, name: hosted-spike}
  infrastructure:
    templateRef: {apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2, kind: ProxmoxClusterTemplate, name: hosted-spike}
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: s6t, namespace: $NS}
spec:
  topology:
    classRef: {name: hosted-spike}
    version: v1.36.7
    controlPlane: {replicas: 1}
EOT
T1=$SECONDS
KCP=""
for _ in $(seq 24); do KCP="$(k -n $NS get kamajicontrolplane -l cluster.x-k8s.io/cluster-name=s6t -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)"; [ -n "$KCP" ] && break; sleep 5; done
if [ -n "$KCP" ] && until_ok 120 "Service of the class cluster ($KCP)" has_svc "$KCP" $NS; then
  expose "$KCP" 192.0.2.51 $NS
  until_ok 300 "class cluster's control plane Available" k -n $NS wait cluster/s6t --for=condition=ControlPlaneAvailable --timeout=5s &&
    note "control plane from a class in $((SECONDS - T1))s"
fi
show k -n $NS get cluster s6t -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason} {.message}{"\n"}{end}'
# Does the topology controller fight Kamaji's provider over the endpoint?
sleep 60
show k -n $NS get kamajicontrolplane,proxmoxcluster -o custom-columns='KIND:.kind,NAME:.metadata.name,GEN:.metadata.generation,EP:.spec.controlPlaneEndpoint.host'

note "== deletion"
for c in s6t s6; do
  t=$SECONDS; k -n $NS delete cluster $c --wait=true --timeout=10m && note "ok    cluster $c deleted in $((SECONDS - t))s"
done
show k -n $NS get all,tenantcontrolplanes,secrets
show pve qm list
note done
