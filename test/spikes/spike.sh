#!/usr/bin/env bash
# S7: the Flatcar image on Proxmox by itself, with Ignition from a cloud-init
# drive as CAPMOX attaches one; then as a CAPMOX worker of a Kamaji cluster.
set -uo pipefail
. "$(dirname "$0")/lib.sh"
note "image: $(pve qm config 7001 | tr '\n' ' ')"
pve 'cat > /var/lib/vz/snippets/s7.ign <<EOT
{"ignition":{"version":"3.4.0"},"storage":{"files":[{"path":"/etc/s7","mode":420,"contents":{"source":"data:,hello"}}]}}
EOT
qm clone 7001 7050 --name s7
qm set 7050 --memory 3072 --cores 2 --ide2 ci-thin:cloudinit --citype nocloud --cicustom user=local:snippets/s7.ign --serial0 socket' 
pve 'qm start 7050'
gx() { pve qm agent "$1" ping >/dev/null 2>&1 || { echo "no guest agent"; return 1; }; local v=$1; shift; pve "qm guest exec $v --timeout 30 -- $*" | python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(d.get("out-data",""), d.get("err-data",""), "exit", d.get("exitcode"))'; }
ga() { gx 7050 "$@"; }
until_ok 300 "guest agent answers" pve qm agent 7050 ping || { pve 'timeout 5 socat - UNIX-CONNECT:/var/run/qemu-server/7050.serial0 | tail -30'; exit 1; }
show ga cat /etc/s7
show ga cat /etc/os-release
show ga systemctl is-system-running
show ga systemctl --failed --no-legend
show ga ls /opt/bin
show ga systemctl status containerd --no-pager
show ga which iscsiadm mount.nfs
show ga systemctl list-unit-files iscsid.service iscsi.service iscsid.socket qemu-guest-agent.service sshd.socket kubelet.service
show ga grep -c . /home/core/.ssh/authorized_keys
show ga passwd -S core

note "== stage 2: a Flatcar worker through CAPMOX (Ignition) joins a Kamaji control plane"
pve 'qm stop 7050; qm destroy 7050 --purge' >/dev/null 2>&1
KAMAJI=26.12.4-edge KCP_PROVIDER=v0.22.0 CILIUM=1.20.5 NS=s6 LB=192.0.2.50
KIND_IP="$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' kurnik-control-plane)"
w() { kubectl --kubeconfig "$WORK/s6.kubeconfig" "$@"; }
worker_vm() { pve qm list | awk '$1 >= 7050 && $1 <= 7069 {print $1; exit}'; }
fail() { note "STOP  $*"; diag; exit 1; }
diag() {
  show k -n $NS get machines,proxmoxmachines,machinedeployments -o wide
  show helm --kubeconfig "$WORK/s6.kubeconfig" list -A
  show w get nodes,ds,pods -A -o wide
  note "$ describe of the Cilium pods, the end"; w -n kube-system describe pods -l k8s-app=cilium 2>&1 | tail -30 | cut -c1-300 | tee -a "$RESULTS"
  for c in mount-cgroup apply-sysctl-overwrites mount-bpf-fs clean-cilium-state install-cni-binaries config cilium-agent; do show w -n kube-system logs ds/cilium -c $c --tail=6; done
  show w -n kube-system get events --field-selector type=Warning
  show pve "qm list 2>/dev/null"
  vm="$(worker_vm)"; [ -n "$vm" ] || return
  show pve qm config "$vm"
  for c in "ip -4 addr" "systemctl --failed --no-legend" "systemctl status kubeadm.service --no-pager" "tail -c 2500 /var/log/kubeadm-service.log" \
    "journalctl -u kubelet -n 15 --no-pager" "journalctl -u containerd -n 8 --no-pager"; do note "vm: $c"; show gx "$vm" $c; done
}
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


# kurnik init does not turn Ignition on; so the class would need it to.
note "bootstrap provider's gates: $(k -n capi-kubeadm-bootstrap-system get deploy capi-kubeadm-bootstrap-controller-manager -o jsonpath='{.spec.template.spec.containers[0].args}')"
k -n capi-kubeadm-bootstrap-system get deploy capi-kubeadm-bootstrap-controller-manager -o json |
  sed 's/KubeadmBootstrapFormatIgnition=false/KubeadmBootstrapFormatIgnition=true/' | k apply -f - >/dev/null
k -n capi-kubeadm-bootstrap-system rollout status deploy/capi-kubeadm-bootstrap-controller-manager --timeout=3m || fail "bootstrap provider"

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
EOT
k apply -f - <<EOT || fail "workers refused"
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
      checks: {skipQemuGuestAgent: false, skipCloudInitStatus: true}
      vmIDRange: {start: 7050, end: 7069}
      numCores: 2
      memoryMiB: 3072
      disks: {bootVolume: {disk: scsi0, sizeGb: 20}}
      network: {networkDevices: [{name: net0, bridge: $VNET, model: virtio}]}
EOT
k apply -f - <<'EOT' || fail "bootstrap config refused"
apiVersion: bootstrap.cluster.x-k8s.io/v1beta2
kind: KubeadmConfigTemplate
metadata: {name: s6-worker, namespace: s6}
spec:
  template:
    spec:
      format: ignition
      ignition:
        containerLinuxConfig:
          additionalConfig: |-
            systemd:
              units:
              # No SSH key on the node: these three units would only fail.
              - {name: sshkeys.service, mask: true}
              - {name: "coreos-metadata-sshkeys@core.service", mask: true}
              - {name: update-ssh-keys-after-ignition.service, mask: true}
              - name: kubeadm.service
                enabled: true
                dropins:
                - name: 10-flatcar.conf
                  contents: |
                    [Unit]
                    After=containerd.service network-online.target
                    Wants=network-online.target
                    [Service]
                    # The image keeps kubeadm in /opt/bin, not on the default path.
                    Environment=PATH=/opt/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
                    EnvironmentFile=/etc/proxmox-env
                    StandardOutput=append:/var/log/kubeadm-service.log
                    StandardError=inherit
      preKubeadmCommands:
      - envsubst < /etc/kubeadm.yml > /etc/kubeadm.yml.tmp
      - cp /etc/kubeadm.yml.tmp /etc/kubeadm.yml
      joinConfiguration:
        nodeRegistration:
          kubeletExtraArgs:
          - {name: provider-id, value: "proxmox://'${COREOS_CUSTOM_INSTANCE_ID}'"}
EOT
until_ok 180 "Kamaji made the control plane's Service" has_svc s6 $NS || fail "no Service"
expose s6 $LB $NS
until_ok 300 "control plane Ready" sh -c "[ \"\$(kubectl --context kind-kurnik -n $NS get kamajicontrolplane s6 -o jsonpath='{.status.initialization.controlPlaneInitialized}')\" = true ]" || fail "control plane"
note "control plane initialized $((SECONDS - T0))s after apply"
until_ok 120 "workload API answers" sh -c "kubectl --context kind-kurnik -n $NS get secret s6-kubeconfig -o jsonpath='{.data.value}' | base64 -d > $WORK/s6.kubeconfig && kubectl --kubeconfig $WORK/s6.kubeconfig version" || fail "no API"
note "endpoint: Cluster $(k -n $NS get cluster s6 -o jsonpath='{.spec.controlPlaneEndpoint}') ProxmoxCluster $(k -n $NS get proxmoxcluster s6 -o jsonpath='{.spec.controlPlaneEndpoint}')"
# Konnectivity's port appears on the Service only with the control plane.
expose s6 $LB $NS; show k -n $NS get svc s6
# Kamaji binds its administrator to cluster-admin only after the control
# plane reports itself initialized.
until_ok 180 "the administrator's kubeconfig has its rights" w auth can-i '*' '*' --all-namespaces || fail "no rights"
helm --kubeconfig "$WORK/s6.kubeconfig" install cilium cilium --repo https://helm.cilium.io/ --version $CILIUM -n kube-system \
  --set kubeProxyReplacement=true --set k8sServiceHost=$LB --set k8sServicePort=6443 --set operator.replicas=1 \
  --set 'ipam.operator.clusterPoolIPv4PodCIDRList={10.244.0.0/16}' --set l2announcements.enabled=true 2>&1 | tail -2
until_ok 60 "Cilium installed" w -n kube-system get ds cilium || fail "no Cilium"
until_ok 600 "the CAPMOX worker joined and is Ready" sh -c "kubectl --kubeconfig $WORK/s6.kubeconfig get nodes | grep -q ' Ready '" || fail "worker does not join"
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


show w get nodes -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.providerID}{" "}{.status.nodeInfo.osImage}{"\n"}{end}'
vm="$(worker_vm)"
note "== the node: VM $vm"
show gx "$vm" cat /etc/hostname /etc/machine-id
show gx "$vm" systemctl is-system-running
show gx "$vm" systemctl --failed --no-legend
show gx "$vm" ls /home/core/.ssh /home/core/.ssh/authorized_keys.d
show gx "$vm" lsmod
show pve "qm config $vm"
note "== reboot of the node"
b="$(w get nodes -o jsonpath='{.items[0].status.nodeInfo.bootID}')"; pve qm reboot "$vm"
until_ok 300 "the node is back after a reboot" sh -c "[ \"\$(kubectl --kubeconfig $WORK/s6.kubeconfig get nodes -o jsonpath='{.items[0].status.nodeInfo.bootID}')\" != $b ] && kubectl --kubeconfig $WORK/s6.kubeconfig get nodes | grep -q ' Ready '"
show gx "$vm" systemctl --failed --no-legend
show gx "$vm" uptime
note "== scale to 2"
k -n $NS scale machinedeployment s6-workers --replicas=2
until_ok 600 "2 Flatcar workers Ready" sh -c "[ \$(kubectl --kubeconfig $WORK/s6.kubeconfig get nodes --no-headers | grep -c ' Ready ') = 2 ]" || diag
k -n $NS delete cluster s6 --wait=true --timeout=10m && note "ok    deleted"
show pve "qm list 2>/dev/null"
note done
