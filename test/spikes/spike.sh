#!/usr/bin/env bash
# Proposal 0003, option A: a hosted control plane reached at two node ports
# that kind publishes on the management host; and network policies around it.
set -uo pipefail
. "$(dirname "$0")/lib.sh"
KAMAJI=26.12.4-edge
KCP_PROVIDER=v0.22.0
CILIUM=1.20.5
NS=s6
LB=192.0.2.1 API=31000 KONN=31001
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
  clusterNetwork: {apiServerPort: $API, pods: {cidrBlocks: [10.244.0.0/16]}, services: {cidrBlocks: [10.96.0.0/16]}}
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
    konnectivity: {server: {port: $KONN}}
  kubelet: {cgroupfs: systemd, preferredAddressTypes: [InternalIP]}
  network: {serviceType: NodePort, serviceAddress: $LB}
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
until_ok 300 "control plane Ready" sh -c "[ \"\$(kubectl --context kind-kurnik -n $NS get kamajicontrolplane s6 -o jsonpath='{.status.initialization.controlPlaneInitialized}')\" = true ]" || fail "control plane"
note "control plane initialized $((SECONDS - T0))s after apply"
until_ok 120 "workload API answers" sh -c "kubectl --context kind-kurnik -n $NS get secret s6-kubeconfig -o jsonpath='{.data.value}' | base64 -d > $WORK/s6.kubeconfig && kubectl --kubeconfig $WORK/s6.kubeconfig version" || fail "no API"
note "endpoint: Cluster $(k -n $NS get cluster s6 -o jsonpath='{.spec.controlPlaneEndpoint}') ProxmoxCluster $(k -n $NS get proxmoxcluster s6 -o jsonpath='{.spec.controlPlaneEndpoint}')"
show k -n $NS get svc s6
until_ok 180 "the administrator has its rights" w auth can-i "*" "*" --all-namespaces
helm --kubeconfig "$WORK/s6.kubeconfig" install cilium cilium --repo https://helm.cilium.io/ --version $CILIUM -n kube-system \
  --set kubeProxyReplacement=true --set k8sServiceHost=$LB --set k8sServicePort=$API --set operator.replicas=1 \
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

show k -n $NS get cluster s6 -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.message}{"\n"}{end}'

# What the tenant's API server can reach in the management cluster: from its
# own network namespace, and through a webhook its administrator makes.
OPERATOR="$(k -n kurnik-system get pods -o jsonpath='{range .items[*]}{.metadata.name} {.status.podIP}{"\n"}{end}' | awk '/controller-manager|operator/ {print $2; exit}')"
APIIP="$(k get svc kubernetes -o jsonpath='{.spec.clusterIP}')"
ETCD="$(k -n kamaji-system get pods -o jsonpath='{range .items[*]}{.metadata.name} {.status.podIP}{"\n"}{end}' | awk '/etcd-0/ {print $2; exit}')"
note "operator $OPERATOR, API $APIIP, etcd $ETCD"
show k -n $NS get pods -o custom-columns='POD:.metadata.name,TOKEN:.spec.automountServiceAccountToken,SA:.spec.serviceAccountName,SC:.spec.securityContext,LABELS:.metadata.labels'
probe() {
  local pod t
  pod="$(k -n $NS get pods -l kamaji.clastix.io/name=s6 --field-selector=status.phase=Running -o name | head -1)"
  for t in "management-API $APIIP 443" "management-API-host $KIND_IP 6443" "operator-webhook $OPERATOR 9443" "own-etcd $ETCD 2379" "Proxmox 192.0.2.10 8006"; do
    set -- $t
    k -n $NS debug "$pod" --image=busybox:1.37 -c "probe-$RANDOM" --attach=true -q -- \
      sh -c "nc -z -w 5 $2 $3 && echo REACHED || echo blocked" </dev/null 2>&1 |
      grep -E 'REACHED|blocked|rror' | sed "s/^/$1: /" | tee -a "$RESULTS"
  done
  w apply -f - >/dev/null <<EOT
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: probe}
webhooks:
- name: probe.example.com
  admissionReviewVersions: [v1]
  sideEffects: None
  timeoutSeconds: 8
  clientConfig: {url: "https://$OPERATOR:9443/x"}
  rules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [configmaps]}]
  namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: default}}
EOT
  sleep 10
  note "webhook of the tenant's administrator to the operator: $(w -n default create configmap probe-$RANDOM 2>&1 | cut -c1-300)"
  w delete validatingwebhookconfiguration probe >/dev/null
}
note "== reach without policies"
probe
k apply -f - <<EOT
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: hosted-s6, namespace: $NS}
spec:
  podSelector: {matchLabels: {kamaji.clastix.io/name: s6}}
  policyTypes: [Ingress, Egress]
  ingress: [{ports: [{port: $API}, {port: $KONN}]}]
  egress:
  - to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kamaji-system}}}]
    ports: [{port: 2379}]
  - to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}}]
    ports: [{port: 53, protocol: UDP}, {port: 53, protocol: TCP}]
EOT
sleep 15
note "== reach with policies"
probe
note "== the cluster still works with the policies, control plane pods made again"
k -n $NS delete pods -l kamaji.clastix.io/name=s6 --wait=true --timeout=2m
until_ok 180 "API answers" w get --raw /readyz
until_ok 120 "kubectl logs" w logs deploy/web
until_ok 120 "kubectl exec" w exec deploy/web -- true
until_ok 180 "an aggregated API" w top nodes
w create deployment again --image=nginx:1.29
until_ok 180 "the controller manager works: a new deployment" w rollout status deploy/again --timeout=5s
note "== another worker joins with the policies"
k -n $NS scale machinedeployment s6-workers --replicas=2
until_ok 900 "2 workers Ready" sh -c "[ \$(kubectl --kubeconfig $WORK/s6.kubeconfig get nodes --no-headers | grep -c ' Ready ') = 2 ]" || show k -n $NS get machines
note "== a restart of kind's node"
docker restart kurnik-control-plane >/dev/null
until_ok 300 "the hosted API answers again" w get --raw /readyz
until_ok 300 "kubectl logs" w logs deploy/web
until_ok 300 "the management API is back" k -n $NS get cluster s6
until_ok 300 "providers are back" k -n capi-system rollout status deploy/capi-controller-manager --timeout=5s
k -n $NS delete cluster s6 --wait=true --timeout=10m && note "ok    deleted"
note done
