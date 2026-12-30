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
#   4. the read API (monitoring.kurnik.run): through the Kubernetes API, a
#      user allowed `get tenants/prometheus` on one Tenant reads its metrics
#      and no other tenant's, and the gateway authorizes the caller itself;
#   5. a batch of samples that an agent sends again is taken;
#   6. alerts: a webhook, Slack and e-mail get a test alert; a blocked address
#      gets nothing, not even through a redirect;
#   7. network policies: from another namespace, Mimir and the object store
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

# An installation has it; the operator reads the store of its backups there.
k create namespace kurnik-system
echo "== install with kurnik monitoring"
(cd "$root" && go run ./cmd/kurnik monitoring --kind-cluster "$kind_cluster" --operator-image "$image" \
  --load-images --monitoring-address 127.0.0.1 \
  --alert-smtp-host 192.0.2.1:25 --alert-smtp-from kurnik@example.com --alert-smtp-insecure)
[[ $(k -n $ns get configmap kurnik-monitoring-gateway -o jsonpath='{.data.url}') == https://127.0.0.1:30443 ]]
echo "== a second run without the options keeps what the first set"
etcd_key() { k -n kurnik-system get secret kurnik-etcd-store -o jsonpath='{.data.secretAccessKey}'; }
backup_key=$(etcd_key)
[[ -n $backup_key ]] || { echo "FAIL  no store for the backups of clusters' etcd" >&2; exit 1; }
key=$(k -n $ns get secret mimir-s3 -o jsonpath='{.data.MIMIR_S3_SECRET_ACCESS_KEY}')
(cd "$root" && go run ./cmd/kurnik monitoring --kind-cluster "$kind_cluster" --operator-image "$image" \
  --alert-webhook-allow 203.0.113.0/24)
alerting() { k -n kurnik-system get secret kurnik-alerting -o "jsonpath={.data.$1}" | base64 -d; }
[[ $(alerting smtpHost) == 192.0.2.1:25 && $(alerting webhookAllow) == 203.0.113.0/24 ]] ||
  { echo "FAIL  a second run lost the mail server, or did not set the allowed network" >&2; exit 1; }
[[ $(k -n $ns get secret mimir-s3 -o jsonpath='{.data.MIMIR_S3_SECRET_ACCESS_KEY}') == "$key" ]] ||
  { echo "FAIL  a second run replaced the object store key" >&2; exit 1; }
[[ $(etcd_key) == "$backup_key" ]] || { echo "FAIL  a second run replaced the backups' key" >&2; exit 1; }
[[ $(k -n $ns get configmap kurnik-monitoring-gateway -o jsonpath='{.data.url}') == https://127.0.0.1:30443 ]] ||
  { echo "FAIL  a second run lost the gateway address" >&2; exit 1; }
[[ $(k -n $ns get certificate kurnik-monitoring-gateway -o jsonpath='{.spec.ipAddresses[0]}') == 127.0.0.1 ]] ||
  { echo "FAIL  a second run took the address out of the certificate" >&2; exit 1; }

echo "== somewhere to send alerts, which Mimir trusts"
sink=$(mktemp -d)
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=alert-sink -keyout "$sink/key" -out "$sink/crt" \
  -addext 'subjectAltName=DNS:alert-sink.default.svc,DNS:alert-sink-blocked.default.svc' 2>/dev/null
k -n default create secret tls alert-sink --cert="$sink/crt" --key="$sink/key"
k -n default create configmap alert-sink-mail --from-file="$here/smtp-sink.sh"
k apply -f "$here/alert-sink.yaml"
k -n $ns create configmap alert-sink-ca --from-file=ca.crt="$sink/crt"
k -n $ns patch deployment mimir --type=strategic -p '{"spec":{"template":{"spec":{
  "containers":[{"name":"mimir","env":[{"name":"SSL_CERT_FILE","value":"/etc/alert-sink/ca.crt"}],
    "volumeMounts":[{"name":"alert-sink-ca","mountPath":"/etc/alert-sink"}]}],
  "volumes":[{"name":"alert-sink-ca","configMap":{"name":"alert-sink-ca"}}]}}}}'
k -n $ns rollout status deployment/mimir --timeout=300s
k -n default wait pod/alert-sink --for=condition=Ready --timeout=180s
blocked=$(k -n default get service alert-sink-blocked -o jsonpath='{.spec.clusterIP}')

echo "== two Tenants (the read API finds a tenant id by the Tenant's name and UID)"
k apply -f "$root/config/crd/bases/kurnik.run_tenants.yaml"
k wait crd/tenants.kurnik.run --for=condition=Established --timeout=60s
for t in tenant-a tenant-b; do
  k apply -f - <<EOT
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: { name: $t }
spec:
  environmentName: main
  quota: { vcpus: 1, memoryGiB: 1, diskGiB: 1, clusters: 1 }
  network: { subnets: [{ cidr: 192.0.2.0/24, gateway: 192.0.2.1, addresses: [192.0.2.20-192.0.2.30] }] }
  storage: [local]
EOT
done
ta=tenant-a_$(k get tenant tenant-a -o jsonpath='{.metadata.uid}')
tb=tenant-b_$(k get tenant tenant-b -o jsonpath='{.metadata.uid}')

echo "== credentials and limits, as the operator writes them"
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
    alertmanager_receivers_firewall_block_private_addresses: false
    alertmanager_receivers_firewall_block_cidr_networks: $blocked/32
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
# Not `curl | grep -q`: grep stops reading at the match, curl can fail on the
# rest, and pipefail makes that a "not found".
limits_loaded() { [[ "$(curl -s http://127.0.0.1:19009/runtime_config)" == *"$tb"* ]]; }
for _ in $(seq 120); do
  limits_loaded && break
  sleep 2
done
limits_loaded ||
  { echo "FAIL  Mimir did not load the operator's limits" >&2; exit 1; }
# The gateway picks the credentials up from its watch.
sleep 2

echo "== isolation checks against kurnik's gateway"
AUTH=bearer TENANT_A=$ta TENANT_B=$tb CURL_OPTS="--cacert $ca $resolve" \
  "$root/test/monitoring-spike/check.sh" "$gw" "$ra" "$rb" "$wa" http://127.0.0.1:19009

echo
echo "== the read API, through the Kubernetes API"
k wait apiservice/v1alpha1.monitoring.kurnik.run --for=condition=Available --timeout=180s
api=/apis/monitoring.kurnik.run/v1alpha1/tenants
q='api/v1/query?query=count(kurnik_spike_probe)'
out=$(k get --raw "$api/tenant-a/prometheus/$q")
[[ $(jq -r '.data.result[0].value[1]' <<<"$out") -ge 1 ]] && echo "PASS  an admin reads tenant-a's metrics" ||
  { echo "FAIL  admin read of tenant-a: $out" >&2; exit 1; }
# alice may read tenant-a only. The operator does not run here, so the
# grant it gives a tenant's owners is written by hand; its exact rule is
# pinned by TestTenantMetricsReaderRole.
k apply -f - <<EOT
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: { name: "kurnik:tenant-metrics-reader:tenant-a" }
rules:
- { apiGroups: [monitoring.kurnik.run], resources: [tenants/prometheus], resourceNames: [tenant-a], verbs: [get] }
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: { name: "kurnik:tenant-metrics-reader:tenant-a" }
roleRef: { apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: "kurnik:tenant-metrics-reader:tenant-a" }
subjects: [{ apiGroup: rbac.authorization.k8s.io, kind: User, name: alice }]
EOT
sleep 2
out=$(k --as=alice get --raw "$api/tenant-a/prometheus/$q")
[[ $(jq -r '.status' <<<"$out") == success ]] && echo "PASS  tenant-a's owner reads its metrics" ||
  { echo "FAIL  owner read of tenant-a: $out" >&2; exit 1; }
if out=$(k --as=alice get --raw "$api/tenant-b/prometheus/$q" 2>&1); then
  echo "FAIL  tenant-a's owner reads tenant-b: $out" >&2; exit 1
fi
grep -q Forbidden <<<"$out" && echo "PASS  tenant-a's owner is refused tenant-b: Forbidden" ||
  { echo "FAIL  tenant-b refusal: $out" >&2; exit 1; }
# Each tenant's view through the read API holds the series the isolation
# checks wrote for it and none of the other's (a wrong or empty tenant id
# would not; the limit checks add a-burst and b-burst clusters).
lv='api/v1/label/cluster/values?match%5B%5D=kurnik_spike_probe'
view() { k get --raw "$api/$1/prometheus/$lv" | jq -r '.data | sort | join(",")'; }
check_view() { # TENANT OWN... -- OTHERS...
  local t=$1 got c own=1
  shift
  got=",$(view "$t"),"
  for c in "$@"; do
    if [[ $c == -- ]]; then own=0; continue; fi
    if [[ $own == 1 && $got != *",$c,"* ]] || [[ $own == 0 && $got == *",$c,"* ]]; then
      echo "FAIL  $t's view through the read API: clusters ${got:1:-1}" >&2; exit 1
    fi
  done
  echo "PASS  $t's view through the read API holds its own series only (${got:1:-1})"
}
check_view tenant-a a1 a-writer -- b1 injected b-burst
check_view tenant-b b1 injected -- a1 a-writer a-burst
if out=$(k get --raw "$api/tenant-a/prometheus/api/v1/push" 2>&1); then
  echo "FAIL  the read API serves a write path: $out" >&2; exit 1
fi
echo "PASS  the read API serves no write path"
code=$(k -n default run probe-api-$RANDOM --rm -i --restart=Never --image=curlimages/curl:8.11.1 -q -- \
  curl -sk -o /dev/null -w '%{http_code}' --max-time 5 \
  "https://kurnik-monitoring-api.$ns.svc$api/tenant-a/prometheus/$q" 2>/dev/null | head -c 3 || true)
[[ $code == 401 ]] && echo "PASS  the read API refuses a caller that is not the API server: 401" ||
  { echo "FAIL  read API without the front-proxy certificate: $code" >&2; exit 1; }
# Even with the API server's own front-proxy certificate, the read API
# authorizes the caller it names: bob has no grant, alice has tenant-a's.
apiip=$(k -n $ns get service kurnik-monitoring-api -o jsonpath='{.spec.clusterIP}')
fpcall() { # USER: the HTTP status of a read of tenant-a from the control-plane node
  docker exec "$kind_cluster-control-plane" curl -sk -o /dev/null -w '%{http_code}' --max-time 5 \
    --cert /etc/kubernetes/pki/front-proxy-client.crt --key /etc/kubernetes/pki/front-proxy-client.key \
    -H "X-Remote-User: $1" -H 'X-Remote-Group: system:authenticated' "https://$apiip$api/tenant-a/prometheus/$q"
}
code=$(fpcall bob)
# The 403 is the gateway's own: the API server was not asked.
[[ $code == 403 ]] && echo "PASS  the read API refuses a caller without a grant, front-proxy certificate or not: 403" ||
  { echo "FAIL  bob through the front-proxy certificate: $code" >&2; exit 1; }
code=$(fpcall alice)
[[ $code == 200 ]] && echo "PASS  the read API serves alice through the front-proxy certificate: 200" ||
  { echo "FAIL  alice through the front-proxy certificate: $code" >&2; exit 1; }

echo
echo "== a batch sent again is taken"
# An agent whose answer was lost sends the same samples again; the older one of
# the series is then out of order.
now=$(date +%s)
batch='{"resourceMetrics":[{"resource":{},"scopeMetrics":[{"metrics":[{"name":"kurnik_again_probe","gauge":{"dataPoints":['
batch+="{\"asDouble\":1,\"timeUnixNano\":\"$((now - 60))000000000\"},{\"asDouble\":2,\"timeUnixNano\":\"${now}000000000\"}]}}]}]}]}"
for try in first second; do
  # shellcheck disable=SC2086
  out=$(curl -s -w ' %{http_code}' --cacert "$ca" $resolve -H "Authorization: Bearer $wa" \
    -H 'Content-Type: application/json' -X POST "$gw/otlp/v1/metrics" -d "$batch" | tr -d '\0')
  if [[ $out == *" 200" ]] && ! grep -qiE 'rejected|err-mimir' <<<"$out"; then
    echo "PASS  the $try time: 200"
  else
    echo "FAIL  the $try time: $out" >&2; exit 1
  fi
done

echo
echo "== alerts are sent, and not to a blocked address"
(cd "$root" && KURNIK_E2E_MIMIR=http://127.0.0.1:19009 KURNIK_E2E_TENANT=$ta \
  go test -count=1 -v -run TestAlertsAreSent ./test/monitoring)
web=$(k -n default logs alert-sink -c web | grep ^POST || true)
mail=$(k -n default exec alert-sink -c mail -- cat /tmp/mail || true)
for path in json slack; do
  grep "^POST alert-sink.default.svc /$path " <<<"$web" | grep -q 'This is a test from kurnik' ||
    { echo "FAIL  no test alert at /$path: $web" >&2; exit 1; }
done
grep -q 'This is a test from kurnik' <<<"$mail" || { echo "FAIL  no test alert by mail: $mail" >&2; exit 1; }
echo "PASS  a webhook, Slack and e-mail got their test alert"
grep -q ' /redirect ' <<<"$web" || { echo "FAIL  nothing came to be redirected: $web" >&2; exit 1; }
if grep -E '^POST alert-sink-blocked| /(other|redirected) ' <<<"$web"; then
  echo "FAIL  an alert came to a blocked address, or to another receiver" >&2; exit 1
fi
echo "PASS  nothing came to a blocked address, redirected or not, nor to another receiver"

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
