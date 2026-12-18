#!/usr/bin/env bash
# End-to-end check of managed monitoring as kurnik installs it (decision
# 0031, contract dev-docs/contracts/monitoring.md), on a kind cluster:
#
#   1. kurnik monitoring installs SeaweedFS, Mimir and the gateway from
#      config/monitoring, with the operator's image (built and loaded first);
#   2. credentials are written as the operator writes them (hashes in
#      labelled Secrets) and limits as it writes them (kurnik-mimir-limits);
#   3. the spike's isolation checks (test/monitoring-spike/check.sh) run
#      against kurnik's gateway with bearer tokens;
#   4. network policies: from another namespace, Mimir and the object store
#      are unreachable and the gateway answers.
#
# Usage: KIND_CLUSTER=monitoring IMAGE=kurnik-operator:e2e test/monitoring/kind.sh
# The kind cluster and the image must exist; cert-manager must be installed.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
kind_cluster=${KIND_CLUSTER:-monitoring}
image=${IMAGE:-kurnik-operator:e2e}
ctx=kind-$kind_cluster
ns=kurnik-monitoring
k() { kubectl --context "$ctx" "$@"; }

echo "== install with kurnik monitoring"
(cd "$root" && go run ./cmd/kurnik monitoring --kind-cluster "$kind_cluster" --operator-image "$image" \
  --load-images --monitoring-address 127.0.0.1)
[[ $(k -n $ns get configmap kurnik-monitoring-gateway -o jsonpath='{.data.url}') == https://127.0.0.1:30443 ]]
echo "== a second run without the options keeps what the first set"
key=$(k -n $ns get secret mimir-s3 -o jsonpath='{.data.MIMIR_S3_SECRET_ACCESS_KEY}')
(cd "$root" && go run ./cmd/kurnik monitoring --kind-cluster "$kind_cluster" --operator-image "$image")
[[ $(k -n $ns get secret mimir-s3 -o jsonpath='{.data.MIMIR_S3_SECRET_ACCESS_KEY}') == "$key" ]] ||
  { echo "FAIL  a second run replaced the object store key" >&2; exit 1; }
[[ $(k -n $ns get configmap kurnik-monitoring-gateway -o jsonpath='{.data.url}') == https://127.0.0.1:30443 ]] ||
  { echo "FAIL  a second run lost the gateway address" >&2; exit 1; }
[[ $(k -n $ns get certificate kurnik-monitoring-gateway -o jsonpath='{.spec.ipAddresses[0]}') == 127.0.0.1 ]] ||
  { echo "FAIL  a second run took the address out of the certificate" >&2; exit 1; }

echo "== credentials and limits, as the operator writes them"
ta=tenant-a_0f8fad5b-d9cb-469f-a165-70867728950e
tb=tenant-b_7c9e6679-7425-40de-944b-e07fc1f90ae7
token() { openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'; }
sha() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }
ra=$(token) rb=$(token) wa=$(token)
creds=kurnik-monitoring-credentials
cred() { # NAME TOKEN TENANT ROLE
  k -n $creds create secret generic "$1" --from-literal=sha256="$(sha "$2")" --from-literal=tenantID="$3" \
    --from-literal=role="$4" --dry-run=client -o yaml |
    k label --local -f - kurnik.run/monitoring-credential=true -o yaml | k apply -f -
}
cred cred-reader-a "$ra" "$ta" read
cred cred-reader-b "$rb" "$tb" read
cred cred-writer-a "$wa" "$ta" write
# tenant-b gets a tiny series limit, so the limit check can show it.
k -n $ns create configmap kurnik-mimir-limits --dry-run=client -o yaml --from-literal=runtime.yaml="overrides:
  $ta:
    max_global_series_per_user: 100000
  $tb:
    max_global_series_per_user: 20
" | k apply -f -

pf=()
trap 'kill "${pf[@]}" 2>/dev/null || true' EXIT
k -n $ns port-forward service/kurnik-monitoring-gateway 18443:443 >/dev/null 2>&1 &
pf+=($!)
k -n $ns port-forward service/mimir 19009:9009 >/dev/null 2>&1 &
pf+=($!)
ca=$(mktemp)
k -n $ns get secret kurnik-monitoring-gateway-tls -o jsonpath='{.data.ca\.crt}' | base64 -d >"$ca"
gw=https://kurnik-monitoring-gateway.kurnik-monitoring.svc:18443
resolve="--resolve kurnik-monitoring-gateway.kurnik-monitoring.svc:18443:127.0.0.1"
for _ in $(seq 60); do
  # shellcheck disable=SC2086
  curl -s -o /dev/null --cacert "$ca" $resolve "$gw/" && break
  sleep 1
done
# The limits reach Mimir through the ConfigMap volume and its reload.
for _ in $(seq 120); do
  curl -s http://127.0.0.1:19009/runtime_config | grep -q "$tb" && break
  sleep 2
done
curl -s http://127.0.0.1:19009/runtime_config | grep -q "$tb" ||
  { echo "FAIL  Mimir did not load the operator's limits" >&2; exit 1; }
# The gateway picks the credentials up from its watch.
sleep 2

echo "== isolation checks against kurnik's gateway"
AUTH=bearer TENANT_A=$ta TENANT_B=$tb CURL_OPTS="--cacert $ca $resolve" \
  "$root/test/monitoring-spike/check.sh" "$gw" "$ra" "$rb" "$wa" http://127.0.0.1:19009

echo
echo "== a revoked credential is refused at once"
k -n $creds delete secret cred-writer-a
sleep 3
# shellcheck disable=SC2086
code=$(curl -s -o /dev/null -w '%{http_code}' --cacert "$ca" $resolve -H "Authorization: Bearer $wa" \
  -H 'Content-Type: application/json' -X POST "$gw/otlp/v1/metrics" -d '{}')
[[ $code == 401 ]] && echo "PASS  revoked token: 401" || { echo "FAIL  revoked token: $code" >&2; exit 1; }

echo
echo "== network policies"
probe() { # URL: the HTTP status from a pod in another namespace, 000 when unreachable
  local pod=probe-$RANDOM
  k -n default run "$pod" --restart=Never --image=curlimages/curl:8.11.1 -- \
    curl -sk -o /dev/null -w '%{http_code}' --max-time 5 "$1" >/dev/null
  k -n default wait "pod/$pod" --for=jsonpath='{.status.phase}'=Succeeded --timeout=120s >/dev/null 2>&1 ||
    k -n default wait "pod/$pod" --for=jsonpath='{.status.phase}'=Failed --timeout=5s >/dev/null 2>&1 || true
  k -n default logs "$pod" 2>/dev/null | head -c 3
  k -n default delete pod "$pod" --wait=false >/dev/null 2>&1 || true
}
code=$(probe http://mimir.$ns.svc:9009/ready)
[[ $code == 000 ]] && echo "PASS  Mimir is unreachable from other namespaces" || { echo "FAIL  Mimir from outside: $code" >&2; exit 1; }
code=$(probe http://seaweedfs.$ns.svc:8333/)
[[ $code == 000 ]] && echo "PASS  the object store is unreachable from other namespaces" || { echo "FAIL  object store from outside: $code" >&2; exit 1; }
code=$(probe https://kurnik-monitoring-gateway.$ns.svc/api/v1/push)
[[ $code == 401 ]] && echo "PASS  the gateway answers other namespaces, and asks for a token" || { echo "FAIL  gateway from outside: $code" >&2; exit 1; }
echo
echo "managed monitoring e2e passed"
