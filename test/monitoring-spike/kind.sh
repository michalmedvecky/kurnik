#!/usr/bin/env bash
# Deploys the monitoring spike (Mimir in monolithic mode behind a gateway) to
# the current kubectl context, for example a fresh kind cluster, and runs
# check.sh against it. Then, as a negative control, it starts Mimir afresh,
# swaps in a gateway that trusts the caller's tenant header and passes every
# path, and requires each of its mistakes to fail a named check.
# Passwords are made per run and stored only in a Secret in the cluster.
#
# Usage: kind create cluster --name monitoring && test/monitoring-spike/kind.sh
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
ns=kurnik-monitoring-spike

# gateway_config FILE: (re)writes the gateway's ConfigMap from FILE.
gateway_config() {
  sed "s/MIMIR_ADDRESS/mimir.$ns.svc:9009/" "$1" |
    kubectl -n "$ns" create configmap gateway --from-file=default.conf=/dev/stdin --dry-run=client -o yaml |
    kubectl apply -f -
}

# wait_for URL NAME: waits until URL answers at all (401 counts).
wait_for() {
  for _ in $(seq 60); do
    curl -s -o /dev/null "$1" && return 0
    sleep 1
  done
  echo "$2 did not answer at $1 within 60 s" >&2
  return 1
}

kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$ns" create configmap mimir \
  --from-file="$here/mimir.yaml" --from-file="$here/overrides.yaml" \
  --from-file="$here/alertmanager-fallback.yaml" --dry-run=client -o yaml | kubectl apply -f -
gateway_config "$here/gateway.conf"

pa=$(openssl rand -hex 12)
pb=$(openssl rand -hex 12)
pw=$(openssl rand -hex 12)
printf 'tenant-a:%s\ntenant-b:%s\ntenant-a-writer:%s\n' \
  "$(openssl passwd -apr1 "$pa")" "$(openssl passwd -apr1 "$pb")" "$(openssl passwd -apr1 "$pw")" |
  kubectl -n "$ns" create secret generic gateway-htpasswd --from-file=htpasswd=/dev/stdin \
    --dry-run=client -o yaml | kubectl apply -f -

kubectl -n "$ns" apply -f "$here/manifests.yaml"
kubectl -n "$ns" rollout status deployment/mimir --timeout=300s
kubectl -n "$ns" rollout status deployment/gateway --timeout=120s

pf=()
trap 'kill "${pf[@]}" 2>/dev/null || true' EXIT
kubectl -n "$ns" port-forward service/gateway 18080:8080 >/dev/null 2>&1 &
pf+=($!)
kubectl -n "$ns" port-forward service/mimir 19009:9009 >/dev/null 2>&1 &
pf+=($!)
wait_for http://127.0.0.1:18080/ gateway
wait_for http://127.0.0.1:19009/ready Mimir

"$here/check.sh" http://127.0.0.1:18080 "$pa" "$pb" "$pw" http://127.0.0.1:19009

echo
echo "== negative control: a gateway that trusts the caller's tenant header and passes every path"
# A fresh store (new pod, new emptyDir), so that only the gateway differs from
# the run above, then the pass-through gateway.
kill "${pf[@]}" 2>/dev/null || true
pf=()
restart() {
  local old
  old=$(kubectl -n "$ns" get pods -l "app.kubernetes.io/name=$1" -o name)
  kubectl -n "$ns" rollout restart "deployment/$1"
  kubectl -n "$ns" rollout status "deployment/$1" --timeout=300s
  # Port-forward must not reach the old pod while it terminates.
  kubectl -n "$ns" wait --for=delete $old --timeout=120s
}
restart mimir
gateway_config "$here/gateway-passthrough.conf"
restart gateway
kubectl -n "$ns" port-forward service/gateway 18081:8080 >/dev/null 2>&1 &
pf+=($!)
kubectl -n "$ns" port-forward service/mimir 19010:9009 >/dev/null 2>&1 &
pf+=($!)
wait_for http://127.0.0.1:18081/ "pass-through gateway"
wait_for http://127.0.0.1:19010/ready Mimir

control=$(mktemp)
if "$here/check.sh" http://127.0.0.1:18081 "$pa" "$pb" "$pw" http://127.0.0.1:19010 >"$control"; then
  cat "$control"
  echo "FAIL  check.sh passed against the pass-through gateway: the checks do not test the gateway" >&2
  exit 1
fi
cat "$control"
# Each mistake of the pass-through gateway must be caught by its own check.
missed=0
for expected in "FAIL  header spoof" "FAIL  federation" "FAIL  write-only credential queries" \
  "FAIL  tenant-b GET /multitenant_alertmanager/configs" "FAIL  tenant-b POST /ingester/shutdown" \
  "FAIL  tenant-a changed default rules"; do
  if grep -q "^$expected" "$control"; then
    echo "PASS  negative control caught: $expected"
  else
    echo "FAIL  negative control did not catch: $expected" >&2
    missed=$((missed + 1))
  fi
done
rm -f "$control"
((missed == 0))
