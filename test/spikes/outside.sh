#!/usr/bin/env bash
# Rancher in a management cluster of its own, without Turtles, imports a
# tenant's cluster the generic way: its agent's manifest applied there.
set -uo pipefail
. "$(dirname "$0")/lib.sh"
RANCHER=2.16.0
LB=192.0.2.50
NS=tenant-rk
PASS="$(openssl rand -hex 16)"
owner() { k --as=alice --as-group=rk-owners --as-group=system:authenticated "$@"; }
w() { kubectl --kubeconfig "$WORK/web.kubeconfig" "$@"; }
r() { kubectl --context kind-rancher "$@"; }
fail() { note "STOP  $*"; show r get pods -A --no-headers; show w -n cattle-system get pods -o wide; show w -n cattle-system logs deploy/cattle-cluster-agent --tail=15; show free -m; exit 1; }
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

tenant rk '{vcpus: 16, memoryGiB: 24, diskGiB: 400, clusters: 3}' || fail "no tenant"
cluster web 1 > /tmp/web.yaml
owner apply -f /tmp/web.yaml || fail "cluster refused"
until_ok 1500 "cluster web Available" k -n $NS wait cluster/web --for=condition=Available --timeout=5s || fail "no cluster"
k -n $NS get secret web-kubeconfig -o jsonpath='{.data.value}' | base64 -d > "$WORK/web.kubeconfig"

note "== Rancher $RANCHER in a kind cluster of its own, turtles=false"
kind create cluster --name rancher --wait 3m 2>&1 | tail -3
KIND_IP="$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' rancher-control-plane)"
r apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.19.1/cert-manager.yaml >/dev/null
r -n cert-manager wait deploy --all --for=condition=Available --timeout=5m || fail "no cert-manager"
helm repo add rancher-latest https://releases.rancher.com/server-charts/latest >/dev/null
helm --kube-context kind-rancher install rancher rancher-latest/rancher --version $RANCHER -n cattle-system --create-namespace \
  --set hostname=rancher.invalid --set replicas=1 --set ingress.enabled=false --set service.type=LoadBalancer \
  --set features=turtles=false --set bootstrapPassword="$PASS" 2>&1 | grep -v -i password | head -5
r -n cattle-system get deploy rancher >/dev/null || fail "Rancher not installed"
until_ok 900 "Rancher runs" r -n cattle-system rollout status deploy/rancher --timeout=5s || fail "no Rancher"
np="$(r -n cattle-system get svc rancher -o jsonpath='{.spec.ports[?(@.port==443)].nodePort}')"
sudo ip addr replace "$LB/32" dev kurnikbr0
for chain in PREROUTING OUTPUT; do sudo iptables -t nat -I $chain -d "$LB" -p tcp --dport 443 -j DNAT --to-destination "$KIND_IP:$np"; done
r patch settings.management.cattle.io server-url --type=merge -p "{\"value\":\"https://$LB\"}"
until_ok 120 "its address answers" curl -skf "https://$LB/ping" || fail "no address"
until_ok 600 "Rancher's webhook runs" r -n cattle-system rollout status deploy/rancher-webhook --timeout=5s

note "== the generic import"
T0=$SECONDS
until_ok 300 "a Rancher cluster is made" sh -c "kubectl --context kind-rancher create -f - -o jsonpath='{.metadata.name}' > /tmp/c <<EOT
apiVersion: management.cattle.io/v3
kind: Cluster
metadata: {generateName: c-}
spec: {displayName: web}
EOT" || fail "no Rancher cluster"
C="$(cat /tmp/c)"
until_ok 120 "a registration token" sh -c "kubectl --context kind-rancher apply -f - <<EOT
apiVersion: management.cattle.io/v3
kind: ClusterRegistrationToken
metadata: {name: import, namespace: $C}
spec: {clusterName: $C}
EOT" || fail "no token"
crt() { r -n "$C" get clusterregistrationtokens.management.cattle.io import -o jsonpath="{.status.$1}"; }
has_url() { [ -n "$(crt manifestUrl)" ]; }
until_ok 120 "the manifest's address" has_url || fail "no manifest"
URL="$(crt manifestUrl)"; SECRET="$(crt tokenSecretName)"
[ -z "$SECRET" ] || URL="${URL//\{token\}/$(r -n "$C" get secret "$SECRET" -o jsonpath='{.data.token}' | base64 -d)}"
curl -skf "$URL" -o /tmp/import.yaml && w apply -f /tmp/import.yaml || fail "manifest not applied"
until_ok 600 "the Rancher cluster is Ready" r wait "clusters.management.cattle.io/$C" --for=condition=Ready --timeout=5s || fail "not imported"
note "imported in $((SECONDS - T0))s"
show r get clusters.management.cattle.io "$C" -o jsonpath='provider {.status.provider} version {.status.version.gitVersion}'
TOKEN="$(curl -sk "https://$LB/v1-public/login" -H 'content-type: application/json' \
  -d "{\"type\":\"localProvider\",\"username\":\"admin\",\"password\":\"$PASS\",\"responseType\":\"json\"}" | jq -r '.token // empty')"
note "nodes through Rancher: $(curl -sk -H "Authorization: Bearer $TOKEN" "https://$LB/k8s/clusters/$C/api/v1/nodes" | jq -r '.items[]?.metadata.name' | tr '\n' ' ')"
sleep 60
show w get pods -A --no-headers

note "== kurnik after it"
capi_state
show sh -c "kubectl --context kind-kurnik get crd -o name | grep -c cattle.io"
cluster web 2 > /tmp/web2.yaml; owner apply -f /tmp/web2.yaml || note "FAIL  scaling refused"
until_ok 900 "a second worker is Ready" sh -c "[ \$(kubectl --kubeconfig $WORK/web.kubeconfig get nodes --no-headers | grep -c ' Ready ') = 3 ]"
until_ok 120 "Rancher cluster still Ready" r wait "clusters.management.cattle.io/$C" --for=condition=Ready --timeout=5s
show free -m
note "== deletion in kurnik"
t=$SECONDS; owner -n $NS delete cluster web --timeout=10m && note "ok    cluster web deleted in $((SECONDS - t))s" || show k -n $NS get clusters,machines
sleep 120
show r get clusters.management.cattle.io "$C" -o jsonpath='{range .status.conditions[?(@.type=="Ready")]}{.type}={.status} {.reason} {.message}{end}'
note done
