#!/usr/bin/env bash
# Deploys the monitoring spike (Mimir in monolithic mode on SeaweedFS behind a
# gateway) to
# the current kubectl context, for example a fresh kind cluster, and runs
# check.sh against it. Then, as a negative control, it restarts Mimir (fresh
# local state; the bucket is kept),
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

# The object store: one access key, allowed only on the bucket "mimir".
s3_key=mimir
s3_secret=$(openssl rand -hex 20)
printf '{"identities":[{"name":"mimir","credentials":[{"accessKey":"%s","secretKey":"%s"}],"actions":["Admin:mimir","Read:mimir","Write:mimir","List:mimir","Tagging:mimir"]}]}\n' \
  "$s3_key" "$s3_secret" |
  kubectl -n "$ns" create secret generic seaweedfs-s3 --from-file=s3.json=/dev/stdin --dry-run=client -o yaml |
  kubectl apply -f -
kubectl -n "$ns" create secret generic mimir-s3 --from-literal=MIMIR_S3_ACCESS_KEY_ID="$s3_key" \
  --from-literal=MIMIR_S3_SECRET_ACCESS_KEY="$s3_secret" --dry-run=client -o yaml | kubectl apply -f -

pf=()
trap 'kill "${pf[@]}" 2>/dev/null || true' EXIT

# SeaweedFS first: Mimir does not start without its bucket.
kubectl -n "$ns" apply -f "$here/manifests.yaml" -l app.kubernetes.io/name=seaweedfs
kubectl -n "$ns" rollout status deployment/seaweedfs --timeout=300s
kubectl -n "$ns" port-forward service/seaweedfs 18333:8333 >/dev/null 2>&1 &
pf+=($!)
wait_for http://127.0.0.1:18333/ SeaweedFS
# Mimir does not create its bucket. 409 means it exists already.
# The S3 port opens before the filer behind it is ready, so retry.
for _ in $(seq 30); do
  code=$(curl -s -o /dev/null -w '%{http_code}' --aws-sigv4 "aws:amz:us-east-1:s3" \
    --user "$s3_key:$s3_secret" -X PUT http://127.0.0.1:18333/mimir || true)
  [[ $code =~ ^(200|409)$ ]] && break
  sleep 2
done
[[ $code =~ ^(200|409)$ ]] || { echo "creating the bucket failed: $code" >&2; exit 1; }
kubectl -n "$ns" apply -f "$here/manifests.yaml"
kubectl -n "$ns" rollout status deployment/mimir --timeout=300s
kubectl -n "$ns" rollout status deployment/gateway --timeout=120s

kubectl -n "$ns" port-forward service/gateway 18080:8080 >/dev/null 2>&1 &
pf+=($!)
kubectl -n "$ns" port-forward service/mimir 19009:9009 >/dev/null 2>&1 &
pf+=($!)
wait_for http://127.0.0.1:18080/ gateway
wait_for http://127.0.0.1:19009/ready Mimir

"$here/check.sh" http://127.0.0.1:18080 "$pa" "$pb" "$pw" http://127.0.0.1:19009

echo
echo "== the store holds each tenant's blocks under its own prefix"
# Cut and upload the blocks now instead of after two hours.
curl -s -o /dev/null -X POST 'http://127.0.0.1:19009/ingester/flush?wait=true' || true
for tenant in tenant-a tenant-b; do
  found=""
  for _ in $(seq 60); do
    # grep finds nothing until the block is uploaded; that is not an error.
    found=$({ curl -s --aws-sigv4 "aws:amz:us-east-1:s3" --user "$s3_key:$s3_secret" \
      "http://127.0.0.1:18333/mimir?list-type=2&prefix=blocks/$tenant/" | grep -o '<Key>[^<]*meta.json</Key>' || true; } | head -1)
    [[ -n $found ]] && break
    sleep 2
  done
  if [[ -n $found ]]; then
    echo "PASS  a block of $tenant is in the bucket: $found"
  else
    echo "FAIL  no block of $tenant in the bucket after the flush" >&2
    exit 1
  fi
done

echo
echo "== negative control: a gateway that trusts the caller's tenant header and passes every path"
# Mimir restarts with fresh local state (new pod, new emptyDir: the series
# limit counts only in-memory series), while the bucket keeps the first run's
# rules and blocks; none of the named checks below depends on the bucket.
# Then the pass-through gateway.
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
