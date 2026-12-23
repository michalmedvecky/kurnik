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


# Is an import Ready when only kurnik's core runs? Parts a (at once) and a2 (3
# minutes later, as part b was): three imports; at the first that is not,
# where Rancher's goroutines are and what its restart changes.
[ "$PART" = a ] || sleep 180
sel="cluster-api.cattle.io/capi-cluster-owner=web,cluster-api.cattle.io/capi-cluster-owner-ns=$NS"
rc() { k get clusters.management.cattle.io -l "$sel" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null; }
has_rc() { [ -n "$(rc)" ]; }
no_rc() { [ -z "$(rc)" ]; }
conds() { k get clusters.management.cattle.io "$C" -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.lastUpdateTime} {.message}{"\n"}{end}'; }
owner -n $NS label cluster web cluster-api.cattle.io/rancher-auto-import=true
for i in 1 2 3; do
  note "== import $i"
  until_ok 300 "Turtles made a Rancher cluster" has_rc || fail "not imported"
  C="$(rc)"
  if until_ok 420 "import $i is Ready" k wait "clusters.management.cattle.io/$C" --for=condition=Ready --timeout=5s; then
    show conds
  else
    show conds
    show sh -c "kubectl --context kind-kurnik -n cattle-system logs deploy/rancher --since=15m | grep -E '$C|connectivity|level=(error|warning)' | grep -v -i token | tail -25"
    note "-- Rancher's goroutines, by SIGQUIT, which restarts it"
    k -n cattle-system exec deploy/rancher -c rancher -- sh -c 'for p in /proc/[0-9]*; do [ "$(cat $p/comm)" = rancher ] && kill -QUIT "${p#/proc/}"; done'
    sleep 20
    k -n cattle-system logs deploy/rancher -c rancher --previous > "$WORK/dump.txt" 2>&1
    show grep -c '^goroutine ' "$WORK/dump.txt"
    show sh -c "awk -v RS= '/clusterconnected/' '$WORK/dump.txt' | grep -v '^\\s*$' | head -60"
    until_ok 600 "Rancher runs again" k -n cattle-system rollout status deploy/rancher --timeout=5s
    until_ok 600 "import $i is Ready after Rancher's restart" k wait "clusters.management.cattle.io/$C" --for=condition=Ready --timeout=5s
    show conds
  fi
  [ $i = 3 ] && break
  k delete clusters.management.cattle.io "$C" --timeout=3m
  until_ok 300 "taken out" no_rc
  until_ok 300 "the agent is gone" sh -c "! kubectl --kubeconfig $WORK/web.kubeconfig get ns cattle-system"
  owner -n $NS annotate cluster web imported-
done
show k get deploy -A -l cluster.x-k8s.io/provider=cluster-api
show free -m
note done
