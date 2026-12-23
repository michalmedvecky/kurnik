#!/usr/bin/env bash
# Runs Rancher in a kind cluster of its own beside the management cluster, for
# TestRancherImport: https://192.0.2.50 on the runner's bridge, which the
# tenants' nodes reach like a server of the site. kubectl context: kind-rancher.
# Run after `kurnik init`; it keeps the current context.
set -euo pipefail

ADDRESS=192.0.2.50
RANCHER=2.16.0
CERT_MANAGER=v1.19.1

r() { kubectl --context kind-rancher "$@"; }
# Tries a command every 5 s for up to $1 s.
retry() {
  local end=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$end" ] || { echo "not within the time: $*" >&2; "$@"; return 1; }
    sleep 5
  done
}

context="$(kubectl config current-context)"
kind create cluster --name rancher --wait 3m
kubectl config use-context "$context"

r apply -f "https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER/cert-manager.yaml" >/dev/null
r -n cert-manager wait deploy --all --for=condition=Available --timeout=5m
# Its defaults, as docs/rancher.md asks. Nobody signs in: the test uses the API.
helm --kube-context kind-rancher install rancher rancher --repo https://releases.rancher.com/server-charts/latest \
  --version "$RANCHER" -n cattle-system --create-namespace --set hostname=rancher.invalid --set replicas=1 \
  --set ingress.enabled=false --set service.type=LoadBalancer --set bootstrapPassword="$(openssl rand -hex 16)" >/dev/null
r -n cattle-system rollout status deploy/rancher --timeout=15m

node="$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' rancher-control-plane)"
port="$(r -n cattle-system get svc rancher -o jsonpath='{.spec.ports[?(@.port==443)].nodePort}')"
sudo ip addr replace "$ADDRESS/32" dev kurnikbr0
for chain in PREROUTING OUTPUT; do
  sudo iptables -t nat -I "$chain" -d "$ADDRESS" -p tcp --dport 443 -j DNAT --to-destination "$node:$port"
done
retry 300 r patch settings.management.cattle.io server-url --type=merge -p "{\"value\":\"https://$ADDRESS\"}"
retry 120 curl -skf -m 5 "https://$ADDRESS/ping"
# An import needs Cluster API's CRDs, which Turtles installs.
retry 600 r -n cattle-turtles-system rollout status deploy/rancher-turtles-controller-manager --timeout=5s
retry 600 r -n cattle-system rollout status deploy/rancher-webhook --timeout=5s
echo "Rancher $RANCHER ready at https://$ADDRESS"
