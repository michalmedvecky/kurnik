#!/usr/bin/env bash
# Deploys the monitoring spike (Mimir in monolithic mode behind a gateway) to
# the current kubectl context, for example a fresh kind cluster, and runs
# check.sh against it. Passwords are made per run and never written to disk
# outside the cluster.
#
# Usage: kind create cluster --name monitoring && test/monitoring-spike/kind.sh
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
ns=kurnik-monitoring-spike

kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$ns" create configmap mimir \
  --from-file="$here/mimir.yaml" --from-file="$here/overrides.yaml" \
  --from-file="$here/alertmanager-fallback.yaml" --dry-run=client -o yaml | kubectl apply -f -
sed "s/MIMIR_ADDRESS/mimir.$ns.svc:9009/" "$here/gateway.conf" |
  kubectl -n "$ns" create configmap gateway --from-file=default.conf=/dev/stdin --dry-run=client -o yaml |
  kubectl apply -f -

pa=$(openssl rand -hex 12)
pb=$(openssl rand -hex 12)
printf 'tenant-a:%s\ntenant-b:%s\n' "$(openssl passwd -apr1 "$pa")" "$(openssl passwd -apr1 "$pb")" |
  kubectl -n "$ns" create secret generic gateway-htpasswd --from-file=htpasswd=/dev/stdin \
    --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "$ns" apply -f "$here/manifests.yaml"
kubectl -n "$ns" rollout status deployment/mimir --timeout=300s
kubectl -n "$ns" rollout status deployment/gateway --timeout=120s

kubectl -n "$ns" port-forward service/gateway 18080:8080 >/dev/null 2>&1 &
pf_gateway=$!
kubectl -n "$ns" port-forward service/mimir 19009:9009 >/dev/null 2>&1 &
pf_mimir=$!
trap 'kill $pf_gateway $pf_mimir' EXIT
for _ in $(seq 30); do
  curl -s -o /dev/null http://127.0.0.1:18080/ && break
  sleep 1
done

for _ in $(seq 30); do
  curl -s -o /dev/null http://127.0.0.1:19009/ready && break
  sleep 1
done

"$here/check.sh" http://127.0.0.1:18080 "$pa" "$pb" http://127.0.0.1:19009
