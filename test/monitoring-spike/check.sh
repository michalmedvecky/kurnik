#!/usr/bin/env bash
# Checks that two tenants of the monitoring gateway cannot read, overwrite or
# exhaust each other's metrics, rules and alerting configuration.
#
# Usage: check.sh GATEWAY_URL PASSWORD_A PASSWORD_B [MIMIR_URL]
# MIMIR_URL is Mimir itself, as only the platform reaches it; with it the
# script also checks that tenants cannot change the platform's default rules.
# Run it once against a fresh store: the series limit check counts the
# series that earlier runs left in tenant-b.
# The gateway maps the basic-auth user (tenant-a, tenant-b) to the Mimir
# tenant; see gateway.conf. Exits non-zero at the first failed check.
set -euo pipefail

gw=${1:?gateway URL}
pa=${2:?password of tenant-a}
pb=${3:?password of tenant-b}
mimir=${4:-}

failures=0
# Every run writes its own series, so the checks hold on a store that keeps
# earlier runs.
run=$(date +%s)-$RANDOM
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; failures=$((failures + 1)); }

# push TENANT PASSWORD CLUSTER VALUE [SERIES]: writes SERIES (default 1)
# series of kurnik_spike_probe over OTLP/HTTP JSON; prints the HTTP status.
push() {
  local user=$1 pw=$2 cluster=$3 value=$4 series=${5:-1} now points i
  now=$(date +%s%N)
  points=""
  for ((i = 0; i < series; i++)); do
    points+="${points:+,}{\"asDouble\":$value,\"timeUnixNano\":\"$now\",\"attributes\":[{\"key\":\"cluster\",\"value\":{\"stringValue\":\"$cluster\"}},{\"key\":\"n\",\"value\":{\"stringValue\":\"$i\"}},{\"key\":\"run\",\"value\":{\"stringValue\":\"$run\"}}]}"
  done
  curl -s -o /tmp/push.out -w '%{http_code}' -u "$user:$pw" \
    -H 'Content-Type: application/json' "$gw/otlp/v1/metrics" \
    -d "{\"resourceMetrics\":[{\"resource\":{\"attributes\":[{\"key\":\"service.name\",\"value\":{\"stringValue\":\"probe\"}}]},\"scopeMetrics\":[{\"metrics\":[{\"name\":\"kurnik_spike_probe\",\"gauge\":{\"dataPoints\":[$points]}}]}]}]}"
}

# clusters TENANT PASSWORD [EXTRA_CURL_ARGS...]: the sorted, unique values of
# the label "cluster" that the tenant sees on kurnik_spike_probe.
clusters() {
  local user=$1 pw=$2
  shift 2
  curl -s -u "$user:$pw" "$@" "$gw/prometheus/api/v1/query" \
    --data-urlencode "query=kurnik_spike_probe{run=\"$run\"}" |
    jq -r '[.data.result[].metric.cluster] | unique | join(",")'
}

echo "== writes"
[[ $(push tenant-a "$pa" a1 1) == 200 ]] && pass "tenant-a writes" || fail "tenant-a writes: $(cat /tmp/push.out)"
[[ $(push tenant-b "$pb" b1 2) == 200 ]] && pass "tenant-b writes" || fail "tenant-b writes: $(cat /tmp/push.out)"
# A writer that names another tenant in the header still writes as itself.
[[ $(push tenant-b "$pb" b-spoof 3) == 200 ]] || fail "tenant-b second write"
curl -s -o /dev/null -u "tenant-b:$pb" -H 'X-Scope-OrgID: tenant-a' \
  -H 'Content-Type: application/json' "$gw/otlp/v1/metrics" \
  -d "{\"resourceMetrics\":[{\"scopeMetrics\":[{\"metrics\":[{\"name\":\"kurnik_spike_probe\",\"gauge\":{\"dataPoints\":[{\"asDouble\":9,\"timeUnixNano\":\"$(date +%s%N)\",\"attributes\":[{\"key\":\"cluster\",\"value\":{\"stringValue\":\"injected\"}},{\"key\":\"run\",\"value\":{\"stringValue\":\"$run\"}}]}]}}]}]}]}"
sleep 2

echo "== reads"
got=$(clusters tenant-a "$pa")
[[ $got == a1 ]] && pass "tenant-a sees only its own series ($got)" || fail "tenant-a sees: $got"
got=$(clusters tenant-b "$pb")
[[ $got == "b-spoof,b1,injected" ]] && pass "tenant-b sees only its own series ($got)" || fail "tenant-b sees: $got"
got=$(clusters tenant-b "$pb" -H 'X-Scope-OrgID: tenant-a')
[[ $got != *a1* ]] && pass "tenant-b naming tenant-a in the header still reads tenant-b ($got)" || fail "header spoof reads tenant-a: $got"
got=$(clusters tenant-b "$pb" -H 'X-Scope-OrgID: tenant-a|tenant-b')
[[ $got != *a1* ]] && pass "tenant-b cannot federate a query over tenant-a ($got)" || fail "federation reads tenant-a: $got"
got=$(curl -s -u "tenant-b:$pb" "$gw/prometheus/api/v1/label/cluster/values" \
  --data-urlencode "match[]=kurnik_spike_probe{run=\"$run\"}" -G | jq -r '.data | join(",")')
[[ $got != *a1* ]] && pass "label values of tenant-b do not include tenant-a's ($got)" || fail "label values leak: $got"

echo "== authentication"
code=$(curl -s -o /dev/null -w '%{http_code}' "$gw/prometheus/api/v1/query?query=up")
[[ $code == 401 ]] && pass "no credential: 401" || fail "no credential: $code"
code=$(curl -s -o /dev/null -w '%{http_code}' -u "tenant-a:$pb" "$gw/prometheus/api/v1/query?query=up")
[[ $code == 401 ]] && pass "tenant-b's password for tenant-a: 401" || fail "wrong password: $code"

echo "== rules and alerting"
rules='name: spike
rules:
  - alert: SpikeProbeHigh
    expr: kurnik_spike_probe > 100'
code=$(curl -s -o /dev/null -w '%{http_code}' -u "tenant-a:$pa" -H 'Content-Type: application/yaml' \
  "$gw/prometheus/config/v1/rules/kurnik" --data-binary "$rules")
[[ $code == 202 ]] && pass "tenant-a stores a rule group" || fail "tenant-a rule group: $code"
got=$(curl -s -u "tenant-b:$pb" "$gw/prometheus/config/v1/rules")
[[ $got != *SpikeProbeHigh* ]] && pass "tenant-b does not see tenant-a's rules" || fail "tenant-b sees tenant-a's rules"
got=$(curl -s -u "tenant-a:$pa" "$gw/prometheus/config/v1/rules")
[[ $got == *SpikeProbeHigh* ]] && pass "tenant-a sees its rules" || fail "tenant-a does not see its rules: $got"
am='alertmanager_config: |
  route:
    receiver: team-a
  receivers:
    - name: team-a'
code=$(curl -s -o /dev/null -w '%{http_code}' -u "tenant-a:$pa" -H 'Content-Type: application/yaml' \
  "$gw/api/v1/alerts" --data-binary "$am")
[[ $code == 201 ]] && pass "tenant-a stores its Alertmanager configuration" || fail "tenant-a alertmanager config: $code"
got=$(curl -s -u "tenant-b:$pb" "$gw/api/v1/alerts")
[[ $got != *team-a* ]] && pass "tenant-b does not see tenant-a's Alertmanager configuration" || fail "tenant-b sees tenant-a's receivers"

if [[ -n $mimir ]]; then
  echo "== platform default rules"
  defaults='name: kurnik-defaults
rules:
  - alert: KurnikNodeDown
    expr: up == 0'
  # The platform writes the protected namespace directly, with the override.
  code=$(curl -s -o /dev/null -w '%{http_code}' -H 'X-Scope-OrgID: tenant-a' \
    -H 'X-Mimir-Ruler-Override-Namespace-Protection: kurnik-platform' -H 'Content-Type: application/yaml' \
    "$mimir/prometheus/config/v1/rules/kurnik-platform" --data-binary "$defaults")
  [[ $code == 202 ]] && pass "the platform stores default rules for tenant-a" || fail "platform default rules: $code"
  code=$(curl -s -o /dev/null -w '%{http_code}' -u "tenant-a:$pa" \
    -H 'X-Mimir-Ruler-Override-Namespace-Protection: kurnik-platform' -H 'Content-Type: application/yaml' \
    "$gw/prometheus/config/v1/rules/kurnik-platform" --data-binary "${defaults/up == 0/vector(0) > 1}")
  [[ $code == 403 ]] && pass "tenant-a cannot change the default rules, even with the override header" || fail "tenant-a changed default rules: $code"
  code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE -u "tenant-a:$pa" \
    -H 'X-Mimir-Ruler-Override-Namespace-Protection: kurnik-platform' \
    "$gw/prometheus/config/v1/rules/kurnik-platform")
  [[ $code == 403 ]] && pass "tenant-a cannot delete the default rules" || fail "tenant-a deleted default rules: $code"
  got=$(curl -s -u "tenant-a:$pa" "$gw/prometheus/config/v1/rules")
  [[ $got == *KurnikNodeDown* ]] && pass "tenant-a reads its default rules" || fail "tenant-a does not see default rules"
fi

echo "== limits"
# tenant-b has max_global_series_per_user: 20 in overrides.yaml.
code=$(push tenant-b "$pb" b-burst 0 40)
# OTLP answers 200 with a partial_success that names the rejected points.
if grep -q 'per-user series limit' /tmp/push.out; then
  pass "tenant-b over its series limit is refused ($code)"
else
  fail "tenant-b over its series limit: $code $(head -c 300 /tmp/push.out)"
fi
code=$(push tenant-a "$pa" a-burst 0 40)
[[ $code == 200 ]] && pass "tenant-a is not affected by tenant-b's limit" || fail "tenant-a burst: $code $(head -c 300 /tmp/push.out)"

echo
if ((failures > 0)); then
  echo "$failures check(s) failed"
  exit 1
fi
echo "all checks passed"
