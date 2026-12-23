#!/usr/bin/env bash
# Rancher 2.16 with Turtles beside kurnik: is a tenant's cluster imported, does
# it stay healthy, and what do the two do to each other? PART=a keeps kurnik's
# Cluster API core; PART=b lets Turtles install its own, which is its default.
set -uo pipefail
. "$(dirname "$0")/lib.sh"
RANCHER=2.16.0
LB=192.0.2.50
NS=tenant-rk
KIND_IP="$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' kurnik-control-plane)"
PASS="$(openssl rand -hex 16)"
owner() { k --as=alice --as-group=rk-owners --as-group=system:authenticated "$@"; }
w() { kubectl --kubeconfig "$WORK/web.kubeconfig" "$@"; }
# The distinct errors of a deployment, the last ones, without what varies.
errs() { k -n "$1" logs "$2" --tail=3000 2>/dev/null | grep -oE '(err|error)"?[=:] ?"?.*' | sed -E 's/(controller|reconcileID|controllerGroup)="[^"]*"//g' |
  cut -c1-380 | awk '!seen[$0]++' | tail -"${3:-5}"; }
why_not_ready() {
  show k -n cattle-turtles-system logs deploy/rancher-turtles-controller-manager --tail=14
  show k get clusters.management.cattle.io -l "$sel" -o jsonpath='{range .items[0].status.conditions[*]}{.type}={.status} {.message}{"\n"}{end}'
  show w -n cattle-system get deploy,rs,pods -o wide --no-headers
  show w -n cattle-system get events --sort-by=.lastTimestamp --no-headers
  show w -n cattle-system logs deploy/cattle-cluster-agent --tail=15
  show w run ping --image=nginx:1.29 --restart=Never --rm -i --quiet --command -- curl -sk -m 8 "https://$LB/ping"
  show docker exec kurnik-control-plane curl -sk -m 8 "https://$LB/ping"
  show k get settings.management.cattle.io server-url agent-tls-mode -o custom-columns=NAME:.metadata.name,VALUE:.value,DEFAULT:.default
  show sh -c "echo | openssl s_client -connect $LB:443 2>/dev/null | openssl x509 -noout -subject -issuer -ext subjectAltName"
}
diag() {
  show k -n $NS get clusters,machines,machinedeployments,kubeadmcontrolplanes
  show k get clusters.management.cattle.io -o wide
  show k get pods -A --no-headers
  show errs cattle-turtles-system deploy/rancher-turtles-controller-manager 8
  show errs kurnik-system deploy/kurnik-controller-manager 6
  show free -m
}
fail() { note "STOP  $*"; diag; exit 1; }
cond() { k -n $NS get cluster "$1" -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason} {.message}{"\n"}{end}'; }

# An address for the Service $1 of namespace $2, as an administrator's load
# balancer would give it; kind has none.
expose() {
  local np; np="$(k -n "$2" get svc "$1" -o jsonpath='{.spec.ports[?(@.port==443)].nodePort}')"
  sudo ip addr replace "$LB/32" dev kurnikbr0
  for chain in PREROUTING OUTPUT; do
    sudo iptables -t nat -I $chain -d "$LB" -p tcp --dport 443 -j DNAT --to-destination "$KIND_IP:$np"
  done
  # Inside kind, kube-proxy answers for the address, as with a real load balancer.
  k -n "$2" patch svc "$1" --subresource=status --type=merge -p "{\"status\":{\"loadBalancer\":{\"ingress\":[{\"ip\":\"$LB\"}]}}}"
}
cluster() { # name workers
  cat <<EOT
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: $1, namespace: $NS}
spec:
  topology:
    classRef: {name: standard-v0.6.0, namespace: kurnik-system}
    version: $KUBERNETES_VERSION
    variables:
    - {name: controlPlaneSize, value: {vcpus: 2, memoryGiB: 3, diskGiB: 40}}
    - {name: workerSize, value: {vcpus: 2, memoryGiB: 2, diskGiB: 40}}
    controlPlane: {replicas: 1}
    workers:
      machineDeployments:
      - {class: worker, name: pool-1, replicas: $2}
EOT
}
capi_state() {
  show k get deploy -A -l cluster.x-k8s.io/provider=cluster-api -o custom-columns='NS:.metadata.namespace,NAME:.metadata.name,READY:.status.readyReplicas,IMAGE:.spec.template.spec.containers[0].image'
  show k get crd clusters.cluster.x-k8s.io -o jsonpath='version label: {.metadata.labels.cluster\.x-k8s\.io/provider} conversion webhook in: {.spec.conversion.webhook.clientConfig.service.namespace}{"\n"}'
  show sh -c "kubectl --context kind-kurnik get crd clusters.cluster.x-k8s.io -o json | grep -c unhealthyExpressions"
  show k get validatingwebhookconfigurations,mutatingwebhookconfigurations -o custom-columns='NAME:.metadata.name,SERVICE:.webhooks[0].clientConfig.service.namespace' --no-headers
}
api() { curl -sk -H "Authorization: Bearer $TOKEN" "https://$LB$1"; }

note "== the management cluster and a tenant's cluster before Rancher"
note "management cluster $(k version -o json | jq -r .serverVersion.gitVersion)"
capi_state
tenant rk '{vcpus: 16, memoryGiB: 24, diskGiB: 400, clusters: 3}' || fail "no tenant"
cluster web 1 > /tmp/web.yaml
owner apply -f /tmp/web.yaml || fail "cluster refused"
until_ok 1500 "cluster web Available" k -n $NS wait cluster/web --for=condition=Available --timeout=5s || fail "no cluster"
k -n $NS get secret web-kubeconfig -o jsonpath='{.data.value}' | base64 -d > "$WORK/web.kubeconfig"
show free -m
CLUSTER_GEN="$(k -n $NS get machines -o name | sort | tr '\n' ' ')"

note "== Rancher $RANCHER, part $PART (a: Turtles without its Cluster API core, b: defaults)"
helm repo add rancher-latest https://releases.rancher.com/server-charts/latest >/dev/null
# The chart has no value for Turtles' values: a rancher-config that Helm
# adopts has them there before Rancher starts.
k create namespace cattle-system
[ "$PART" = b ] || k apply -f - <<'EOT'
apiVersion: v1
kind: ConfigMap
metadata:
  name: rancher-config
  namespace: cattle-system
  labels: {app.kubernetes.io/managed-by: Helm}
  annotations: {meta.helm.sh/release-name: rancher, meta.helm.sh/release-namespace: cattle-system}
data:
  rancher-turtles: |
    cluster-api-operator:
      cluster-api:
        enabled: false
EOT
T0=$SECONDS
helm --kube-context kind-kurnik install rancher rancher-latest/rancher --version $RANCHER -n cattle-system \
  --set hostname=rancher.invalid --set replicas=1 --set ingress.enabled=false --set service.type=LoadBalancer \
  --set bootstrapPassword="$PASS" 2>&1 | grep -v -i password | head -5
until_ok 900 "Rancher runs" k -n cattle-system rollout status deploy/rancher --timeout=5s || fail "no Rancher"
expose rancher cattle-system
k patch settings.management.cattle.io server-url --type=merge -p "{\"value\":\"https://$LB\"}"
until_ok 900 "Turtles runs" k -n cattle-turtles-system rollout status deploy/rancher-turtles-controller-manager --timeout=5s || fail "no Turtles"
until_ok 600 "Rancher's webhook runs" k -n cattle-system rollout status deploy/rancher-webhook --timeout=5s
note "Rancher and Turtles installed after $((SECONDS - T0))s"
show k -n cattle-system get cm rancher-config -o jsonpath='{.data}'
capi_state
if [ "$PART" = b ]; then
  until_ok 900 "a second Cluster API core exists" k -n cattle-capi-system get deploy capi-controller-manager
  until_ok 300 "and runs" k -n cattle-capi-system rollout status deploy/capi-controller-manager --timeout=5s
  sleep 120
  show k -n cattle-capi-system get capiprovider cluster-api -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason} {.message}{"\n"}{end}'
  capi_state
  show k -n $NS get clusters,machines
  show cond web
  show k get clusterrolebinding capi-manager-rolebinding -o jsonpath='{.roleRef.name} {.subjects}'
  show k get clusterrole capi-aggregated-manager-role -o jsonpath='{.aggregationRule} rules {.rules}'
fi
until_ok 120 "the address answers from the runner" curl -skf "https://$LB/ping"
until_ok 120 "and from the management cluster" docker exec kurnik-control-plane curl -skf -m 5 "https://$LB/ping" || fail "the rig is broken"

note "== what Rancher does to the tenant's namespace, without any import"
show k get namespace $NS -o jsonpath='labels {.metadata.labels} annotations {.metadata.annotations} finalizers {.metadata.finalizers}'
show k -n $NS get cluster web -o jsonpath='labels {.metadata.labels} finalizers {.metadata.finalizers}'
show k -n $NS get rolebindings --no-headers

note "== the tenant's owner asks for the import"
T0=$SECONDS
if owner -n $NS label cluster web cluster-api.cattle.io/rancher-auto-import=true; then note "ok    the owner may set the label"; else
  note "FAIL  the owner may not set the label; an administrator does"; k -n $NS label cluster web cluster-api.cattle.io/rancher-auto-import=true; fi
sel="cluster-api.cattle.io/capi-cluster-owner=web,cluster-api.cattle.io/capi-cluster-owner-ns=$NS"
rc() { k get clusters.management.cattle.io -l "$sel" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null; }
has_rc() { [ -n "$(rc)" ]; }
if until_ok 300 "Turtles made a Rancher cluster" has_rc; then
  C="$(rc)"
  until_ok 300 "the agent is in the workload cluster" w -n cattle-system get deploy cattle-cluster-agent
  until_ok 900 "the Rancher cluster is Ready" k wait "clusters.management.cattle.io/$C" --for=condition=Ready --timeout=5s ||
    why_not_ready
  note "imported $((SECONDS - T0))s after the label"
elif [ "$PART" = b ]; then C=none; why_not_ready
else fail "not imported"; fi
show k get clusters.management.cattle.io "$C" -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.message}{"\n"}{end}'
show k get clusters.management.cattle.io "$C" -o jsonpath='labels {.metadata.labels} provider {.status.provider} driver {.status.driver}'
show k -n $NS get cluster web -o jsonpath='finalizers {.metadata.finalizers} annotations {.metadata.annotations}'
show errs cattle-turtles-system deploy/rancher-turtles-controller-manager

note "== through Rancher"
for path in v1-public/login v3-public/localProviders/local?action=login; do
  TOKEN="$(curl -sk "https://$LB/$path" -H 'content-type: application/json' \
    -d "{\"type\":\"localProvider\",\"username\":\"admin\",\"password\":\"$PASS\",\"responseType\":\"json\"}" | jq -r '.token // empty')"
  [ -n "$TOKEN" ] && break
done
[ -n "$TOKEN" ] && note "ok    signed in" || note "FAIL  no token"
api "/k8s/clusters/$C/api/v1/nodes" | jq -r '.items[]? | .metadata.name + " " + .status.nodeInfo.kubeletVersion' > /tmp/nodes
note "nodes through Rancher's proxy: $(tr '\n' ' ' < /tmp/nodes)"

if [ "$PART" = a ]; then
note "== what runs in the workload cluster now"
sleep 90
show w get pods -A --no-headers
show sh -c "kubectl --kubeconfig $WORK/web.kubeconfig get clusterrolebindings -o custom-columns='NAME:.metadata.name,ROLE:.roleRef.name,SUBJECT:.subjects[*].name' --no-headers | grep -E 'cattle|fleet'"
show w get validatingwebhookconfigurations,mutatingwebhookconfigurations --no-headers
show w top pods -n cattle-system

note "== kurnik after the import"
[ "$CLUSTER_GEN" = "$(k -n $NS get machines -o name | sort | tr '\n' ' ')" ] && note "ok    no machine was replaced" || note "FAIL  machines changed"
show cond web
owner apply -f /tmp/web.yaml && note "ok    the owner applies their file again" || note "FAIL  apply refused"
show k -n $NS get cluster web -o jsonpath='label left: {.metadata.labels.cluster-api\.cattle\.io/rancher-auto-import}'
cluster web 2 > /tmp/web2.yaml; owner apply -f /tmp/web2.yaml || note "FAIL  scaling refused"
until_ok 900 "a second worker is Ready" sh -c "[ \$(kubectl --kubeconfig $WORK/web.kubeconfig get nodes --no-headers | grep -c ' Ready ') = 3 ]"
owner apply -f /tmp/web.yaml; until_ok 600 "and gone again" sh -c "[ \$(kubectl --kubeconfig $WORK/web.kubeconfig get nodes --no-headers | grep -c .) = 2 ]"
until_ok 120 "Rancher cluster still Ready" k wait "clusters.management.cattle.io/$C" --for=condition=Ready --timeout=5s

note "== a new tenant while Rancher's webhook is there"
k apply -f - <<'EOT'
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: later}
spec:
  environmentName: ci
  quota: {vcpus: 1, memoryGiB: 1, diskGiB: 1, clusters: 1}
  owners: ["group:later-owners"]
  network:
    subnets:
    - {cidr: 203.0.113.0/24, gateway: 203.0.113.1, addresses: [203.0.113.20-203.0.113.99], loadBalancerAddresses: [203.0.113.200-203.0.113.219]}
    snat: true
  storage: [ci-thin]
EOT
if ! until_ok 180 "new tenant Ready" k wait tenant/later --for=condition=Ready --timeout=5s; then
  show k get tenant later -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
  show errs kurnik-system deploy/kurnik-controller-manager
  SA="$(k -n kurnik-system get deploy kurnik-controller-manager -o jsonpath='{.spec.template.spec.serviceAccountName}')"
  k create clusterrole kurnik-rancher-psa --verb=updatepsa --resource=projects.management.cattle.io
  k create clusterrolebinding kurnik-rancher-psa --clusterrole=kurnik-rancher-psa --serviceaccount="kurnik-system:$SA"
  until_ok 420 "new tenant Ready once the operator has updatepsa" k wait tenant/later --for=condition=Ready --timeout=5s || show errs kurnik-system deploy/kurnik-controller-manager
fi
k delete tenant later --wait=false; until_ok 300 "the new tenant deleted" sh -c "! kubectl --context kind-kurnik get tenant later"

note "== taken out of Rancher"
k delete clusters.management.cattle.io "$C" --timeout=5m && note "ok    Rancher cluster deleted"
sleep 60
show k -n $NS get cluster web -o jsonpath='imported={.metadata.annotations.imported} finalizers {.metadata.finalizers}'
show w get namespaces --no-headers
show w -n cattle-system get pods --no-headers
has_rc && note "FAIL  imported again" || note "ok    not imported again"
owner -n $NS annotate cluster web imported- && note "ok    the owner may ask again"
until_ok 600 "imported again" sh -c "kubectl --context kind-kurnik wait clusters.management.cattle.io -l '$sel' --for=condition=Ready --timeout=5s | grep -q met"
k get clusters.management.cattle.io -l "$sel" -o jsonpath='{.items[*].status.conditions[?(@.type=="Ready")].status}' | grep -q True || why_not_ready
show k -n $NS get machines
show free -m

fi
if [ "$PART" = b ]; then
note "== a cluster under two cores"
show k -n $NS get clusters,machines
show errs capi-system deploy/capi-controller-manager
show errs cattle-capi-system deploy/capi-controller-manager
show k -n capi-system get lease
show k -n cattle-capi-system get lease
cluster web 2 > /tmp/web2.yaml; owner apply -f /tmp/web2.yaml || note "FAIL  scaling refused"
until_ok 600 "a second worker is Ready" sh -c "[ \$(kubectl --kubeconfig $WORK/web.kubeconfig get nodes --no-headers | grep -c ' Ready ') = 3 ]" ||
  { show cond web; show k -n $NS get machinedeployments,machinesets,machines; }
show errs kurnik-system deploy/kurnik-controller-manager

note "== back: Turtles without its core, and kurnik init again"
k -n cattle-system patch cm rancher-config --type=merge -p '{"data":{"rancher-turtles":"cluster-api-operator: {cluster-api: {enabled: false}}"}}'
k -n cattle-system rollout restart deploy/rancher
until_ok 900 "the second core is gone" sh -c "! kubectl --context kind-kurnik -n cattle-capi-system get deploy capi-controller-manager"
capi_state
if kurnik init --environment "$WORK/environment.yaml" --token-file "$WORK/token" --operator-image kurnik-operator:dev \
  --capmox-image "$CAPMOX_IMAGE" --load-images --monitoring=false > "$WORK/logs/70-init-again.log" 2>&1; then note "ok    kurnik init"; else
  note "FAIL  kurnik init"; show tail -8 "$WORK/logs/70-init-again.log"; fi
capi_state
show k -n $NS get clusters,machines
show k get clusterrolebinding capi-manager-rolebinding -o jsonpath='{.roleRef.name} {.subjects}'

note "== repair: kurnik's Cluster API core applied over what is left"
clusterctl generate provider --core cluster-api:v1.15.0 --target-namespace capi-system > /tmp/core.yaml || note "FAIL  clusterctl generate"
k apply --server-side --force-conflicts -f /tmp/core.yaml > /tmp/apply.log 2>&1 && note "ok    applied" || { note "FAIL  apply"; show tail -5 /tmp/apply.log; }
k -n capi-system rollout restart deploy/capi-controller-manager
until_ok 180 "Cluster API runs" k -n capi-system rollout status deploy/capi-controller-manager --timeout=5s
sleep 60
capi_state
show errs capi-system deploy/capi-controller-manager
cluster web 1 > /tmp/web.yaml; owner apply -f /tmp/web.yaml || note "FAIL  scaling refused"
until_ok 300 "scaled down after the repair" sh -c "[ \$(kubectl --kubeconfig $WORK/web.kubeconfig get nodes --no-headers | grep -c .) = 2 ]"

fi
note "== deletion of an imported cluster"
t=$SECONDS; owner -n $NS delete cluster web --timeout=10m && note "ok    cluster web deleted in $((SECONDS - t))s" ||
  { show k -n $NS get clusters,machines; show k -n $NS get cluster web -o jsonpath='{.metadata.finalizers}'; show errs capi-system deploy/capi-controller-manager; }
show k get clusters.management.cattle.io
show sh -c "ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i $WORK/id_ed25519 root@192.0.2.10 qm list 2>/dev/null | awk '{print \$1, \$2, \$3}'"
if [ "$PART" = a ]; then
note "== a cluster labelled from the start, deleted when its control plane is dead"
cluster dead 1 | sed 's/namespace: tenant-rk}/namespace: tenant-rk, labels: {cluster-api.cattle.io\/rancher-auto-import: "true"}}/' > /tmp/dead.yaml
owner apply -f /tmp/dead.yaml || note "FAIL  refused"
sel="cluster-api.cattle.io/capi-cluster-owner=dead,cluster-api.cattle.io/capi-cluster-owner-ns=$NS"
until_ok 1500 "imported by itself" sh -c "kubectl --context kind-kurnik wait clusters.management.cattle.io -l '$sel' --for=condition=Ready --timeout=5s | grep -q met"
show k -n $NS get machines
for id in $(pve qm list 2>/dev/null | awk '$2 ~ /^dead-cp/ {print $1}'); do pve qm stop "$id" --skiplock; note "stopped VM $id"; done
until_ok 900 "control plane not available" k -n $NS wait cluster/dead --for=condition=ControlPlaneAvailable=False --timeout=5s || show cond dead
t=$SECONDS; owner -n $NS delete cluster dead --timeout=12m && note "ok    cluster dead deleted in $((SECONDS - t))s" || {
  show k -n $NS get clusters,machines; show k -n $NS get cluster dead -o jsonpath='{.metadata.finalizers}'
  show cond dead; show errs cattle-turtles-system deploy/rancher-turtles-controller-manager
  owner -n $NS patch cluster dead --type=merge -p '{"metadata":{"finalizers":null}}' && note "ok    the owner removed the finalizer by hand" || note "FAIL  the owner may not remove it"
  until_ok 60 "cluster dead gone" sh -c "! kubectl --context kind-kurnik -n $NS get cluster dead"; }
show k get clusters.management.cattle.io
fi
note done
