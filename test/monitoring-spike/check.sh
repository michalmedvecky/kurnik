#!/usr/bin/env bash
# Checks that two tenants of the monitoring gateway cannot read, overwrite or
# exhaust each other's metrics, rules and alerting configuration, and cannot
# reach Mimir's admin and cross-tenant endpoints.
#
# Usage: check.sh GATEWAY_URL PASSWORD_A PASSWORD_B PASSWORD_A_WRITER [MIMIR_URL]
# The gateway maps the basic-auth users tenant-a, tenant-b and
# tenant-a-writer (write only) to Mimir tenants; see gateway.conf. With
# AUTH=bearer the three passwords are bearer tokens instead (kurnik's own
# gateway, test/monitoring/), TENANT_A and TENANT_B are the tenants' ids in
# Mimir and CURL_OPTS (for example --cacert FILE) go to every curl. MIMIR_URL
# is Mimir itself, as only the platform reaches it; with it the script also
# checks that tenants cannot change the platform's default rules.
#
# Run it once against a freshly started Mimir: the series limit check counts the series
# that earlier runs left in tenant-b. It runs every check, prints PASS or FAIL
# for each and exits non-zero if any failed.
set -euo pipefail

gw=${1:?gateway URL}
pa=${2:?password of tenant-a}
pb=${3:?password of tenant-b}
pw=${4:?password of tenant-a-writer}
mimir=${5:-}

ta=${TENANT_A:-tenant-a}
tb=${TENANT_B:-tenant-b}
# shellcheck disable=SC2206 # CURL_OPTS is a list of options.
curl_opts=(${CURL_OPTS:-})

# acurl USER PASSWORD CURL_ARGS...: curl as USER.
acurl() {
  local user=$1 pw=$2
  shift 2
  if [[ ${AUTH:-basic} == bearer ]]; then
    curl "${curl_opts[@]}" -H "Authorization: Bearer $pw" "$@"
  else
    curl "${curl_opts[@]}" -u "$user:$pw" "$@"
  fi
}

failures=0
checks=0
pass() { echo "PASS  $*"; checks=$((checks + 1)); }
fail() { echo "FAIL  $*"; checks=$((checks + 1)); failures=$((failures + 1)); }
out=$(mktemp)
trap 'rm -f "$out"' EXIT

# Every run writes its own series, so the read checks hold on a store that
# keeps earlier runs.
run=$(date +%s)-$RANDOM

# otlp CLUSTER VALUE SERIES: an OTLP/HTTP JSON body with SERIES points of
# kurnik_spike_probe.
otlp() {
  local cluster=$1 value=$2 series=$3 now points="" i
  now=$(date +%s%N)
  for ((i = 0; i < series; i++)); do
    points+="${points:+,}{\"asDouble\":$value,\"timeUnixNano\":\"$now\",\"attributes\":[{\"key\":\"cluster\",\"value\":{\"stringValue\":\"$cluster\"}},{\"key\":\"n\",\"value\":{\"stringValue\":\"$i\"}},{\"key\":\"run\",\"value\":{\"stringValue\":\"$run\"}}]}"
  done
  echo "{\"resourceMetrics\":[{\"resource\":{\"attributes\":[{\"key\":\"service.name\",\"value\":{\"stringValue\":\"probe\"}}]},\"scopeMetrics\":[{\"metrics\":[{\"name\":\"kurnik_spike_probe\",\"gauge\":{\"dataPoints\":[$points]}}]}]}]}"
}

# push USER PASSWORD CLUSTER VALUE SERIES [EXTRA_CURL_ARGS...]: writes and
# prints the HTTP status; the body is in $out.
push() {
  local user=$1 pw=$2 cluster=$3 value=$4 series=$5
  shift 5
  acurl "$user" "$pw" -s -o "$out" -w '%{http_code}' "$@" \
    -H 'Content-Type: application/json' "$gw/otlp/v1/metrics" -d "$(otlp "$cluster" "$value" "$series")"
}

# accepted CODE: the last write answered 200 and rejected nothing. OTLP
# answers 200 with a partial_success when some points were refused.
accepted() { [[ $1 == 200 ]] && ! grep -qi 'rejected' "$out"; }

# clusters USER PASSWORD [EXTRA_CURL_ARGS...]: the sorted, unique values of
# the label "cluster" on this run's series, as the user sees them.
clusters() {
  local user=$1 pw=$2
  shift 2
  acurl "$user" "$pw" -s "$@" "$gw/prometheus/api/v1/query" \
    --data-urlencode "query=kurnik_spike_probe{run=\"$run\"}" |
    jq -r '[.data.result[].metric.cluster] | unique | join(",")' 2>/dev/null || echo "(no answer)"
}

# status USER PASSWORD METHOD PATH [EXTRA_CURL_ARGS...]: the HTTP status; the
# body is in $out.
status() {
  local user=$1 pw=$2 method=$3 path=$4
  shift 4
  acurl "$user" "$pw" -s -o "$out" -w '%{http_code}' -X "$method" "$@" "$gw$path"
}

echo "== writes"
code=$(push tenant-a "$pa" a1 1 1)
accepted "$code" && pass "tenant-a writes" || fail "tenant-a writes: $code $(head -c 300 "$out")"
code=$(push tenant-b "$pb" b1 2 1)
accepted "$code" && pass "tenant-b writes" || fail "tenant-b writes: $code $(head -c 300 "$out")"
code=$(push tenant-a-writer "$pw" a-writer 3 1)
accepted "$code" && pass "tenant-a's write-only credential writes" || fail "tenant-a-writer writes: $code $(head -c 300 "$out")"
# A write that names another tenant in the header lands in the writer's own.
code=$(push tenant-b "$pb" injected 9 1 -H "X-Scope-OrgID: $ta")
accepted "$code" && pass "tenant-b writes while naming tenant-a in the header" || fail "tenant-b spoofed write: $code"
sleep 2

echo "== reads"
got=$(clusters tenant-a "$pa")
[[ $got == "a-writer,a1" ]] && pass "tenant-a sees only its own series ($got)" || fail "tenant-a sees: $got"
got=$(clusters tenant-b "$pb")
[[ $got == "b1,injected" ]] && pass "tenant-b sees only its own series, the spoofed write included ($got)" || fail "tenant-b sees: $got"
got=$(clusters tenant-b "$pb" -H "X-Scope-OrgID: $ta")
[[ $got == "b1,injected" ]] && pass "tenant-b naming tenant-a in the header still reads tenant-b ($got)" || fail "header spoof: $got"
got=$(clusters tenant-b "$pb" -H "X-Scope-OrgID: $ta|$tb")
[[ $got == "b1,injected" ]] && pass "tenant-b cannot federate a query over tenant-a ($got)" || fail "federation: $got"
got=$(acurl tenant-b "$pb" -s -G "$gw/prometheus/api/v1/label/cluster/values" \
  --data-urlencode "match[]=kurnik_spike_probe{run=\"$run\"}" | jq -r '.data | join(",")' 2>/dev/null || echo "(no answer)")
[[ $got == "b1,injected" ]] && pass "label values of tenant-b are tenant-b's ($got)" || fail "label values: $got"
code=$(status tenant-a "$pa" GET /prometheus/api/v1/query -G --data-urlencode "query=sum(kurnik_spike_probe{run=\"$run\"}) / 2")
[[ $code == 200 ]] && pass "a GET query with / and quotes in the query string passes the gateway" || fail "GET query with /: $code"
# Some curl versions resolve encoded dot segments themselves; --path-as-is
# sends them as written. Either way the request must not reach Mimir's /config.
code=$(status tenant-a "$pa" GET /prometheus/api/v1/%2e%2e/%2e%2e/config --path-as-is)
[[ $code =~ ^(400|403)$ ]] && pass "an encoded dot segment in the path is refused ($code)" || fail "encoded dot segment: $code"
code=$(status tenant-a-writer "$pw" GET /prometheus/api/v1/query -G --data-urlencode 'query=up')
[[ $code == 403 ]] && pass "the write-only credential cannot query: 403" || fail "write-only credential queries: $code"

echo "== authentication"
code=$(curl "${curl_opts[@]}" -s -o /dev/null -w '%{http_code}' "$gw/prometheus/api/v1/query?query=up")
[[ $code == 401 ]] && pass "no credential: 401" || fail "no credential: $code"
if [[ ${AUTH:-basic} == bearer ]]; then
  code=$(status tenant-a "not-a-token" GET '/prometheus/api/v1/query?query=up')
  [[ $code == 401 ]] && pass "an unknown token: 401" || fail "unknown token: $code"
else
  code=$(status tenant-a "$pb" GET '/prometheus/api/v1/query?query=up')
  [[ $code == 401 ]] && pass "tenant-b's password for tenant-a: 401" || fail "wrong password: $code"
fi

echo "== rules and alerting"
rules='name: spike
rules:
  - alert: SpikeProbeHigh
    expr: kurnik_spike_probe > 100'
code=$(status tenant-a "$pa" POST /prometheus/config/v1/rules/kurnik -H 'Content-Type: application/yaml' --data-binary "$rules")
[[ $code == 202 ]] && pass "tenant-a stores a rule group" || fail "tenant-a rule group: $code"
code=$(status tenant-a "$pa" GET /prometheus/config/v1/rules)
[[ $code == 200 ]] && grep -q SpikeProbeHigh "$out" && pass "tenant-a reads its rules" || fail "tenant-a reads its rules: $code"
code=$(status tenant-b "$pb" GET /prometheus/config/v1/rules)
[[ $code =~ ^(200|404)$ ]] && ! grep -q SpikeProbeHigh "$out" &&
  pass "tenant-b does not see tenant-a's rules ($code)" || fail "tenant-b reads rules: $code $(head -c 200 "$out")"
code=$(status tenant-a-writer "$pw" GET /prometheus/config/v1/rules)
[[ $code == 403 ]] && pass "the write-only credential cannot read rules: 403" || fail "write-only credential reads rules: $code"
am='alertmanager_config: |
  route:
    receiver: team-a
  receivers:
    - name: team-a'
if [[ ${AUTH:-} == bearer ]]; then
  # kurnik's gateway: only the operator writes it (decision 0047).
  for m in GET POST DELETE; do
    code=$(status tenant-a "$pa" $m /api/v1/alerts -H 'Content-Type: application/yaml' --data-binary "$am")
    [[ $code == 403 ]] && pass "tenant-a's Alertmanager configuration, $m: 403" || fail "$m of the Alertmanager configuration: $code"
  done
else
  code=$(status tenant-a "$pa" POST /api/v1/alerts -H 'Content-Type: application/yaml' --data-binary "$am")
  [[ $code == 201 ]] && pass "tenant-a stores its Alertmanager configuration" || fail "tenant-a alertmanager config: $code"
  code=$(status tenant-a "$pa" GET /api/v1/alerts)
  [[ $code == 200 ]] && grep -q team-a "$out" && pass "tenant-a reads its Alertmanager configuration" || fail "tenant-a reads its alertmanager config: $code"
  code=$(status tenant-b "$pb" GET /api/v1/alerts)
  [[ $code =~ ^(200|404)$ ]] && ! grep -q team-a "$out" &&
    pass "tenant-b does not see tenant-a's Alertmanager configuration ($code)" || fail "tenant-b reads alertmanager config: $code $(head -c 200 "$out")"
fi

echo "== Mimir endpoints that are not per tenant"
# These ignore the tenant header: admin actions, status, configuration and
# listings across tenants. A tenant must not reach any of them.
for path in /multitenant_alertmanager/configs /distributor/all_user_stats /runtime_config /config \
  /ingester/tenants /ruler/tenants /compactor/tenants /services /memberlist /ready; do
  code=$(status tenant-b "$pb" GET "$path")
  [[ $code == 403 ]] && pass "tenant-b GET $path: 403" || fail "tenant-b GET $path: $code"
done
for path in /ingester/shutdown /ingester/flush /ingester/prepare-shutdown; do
  code=$(status tenant-b "$pb" POST "$path")
  [[ $code == 403 ]] && pass "tenant-b POST $path: 403" || fail "tenant-b POST $path: $code"
done
code=$(status tenant-b "$pb" DELETE /otlp/v1/metrics)
[[ $code == 403 ]] && pass "tenant-b DELETE on the write path: 403" || fail "DELETE on the write path: $code"

if [[ -n $mimir ]]; then
  echo "== platform default rules"
  defaults='name: kurnik-defaults
rules:
  - alert: KurnikNodeDown
    expr: up == 0'
  # The platform writes the protected namespace directly, with the override.
  code=$(curl -s -o /dev/null -w '%{http_code}' -H "X-Scope-OrgID: $ta" \
    -H 'X-Mimir-Ruler-Override-Namespace-Protection: kurnik-platform' -H 'Content-Type: application/yaml' \
    "$mimir/prometheus/config/v1/rules/kurnik-platform" --data-binary "$defaults")
  [[ $code == 202 ]] && pass "the platform stores default rules for tenant-a" || fail "platform default rules: $code"
  code=$(status tenant-a "$pa" POST /prometheus/config/v1/rules/kurnik-platform \
    -H 'X-Mimir-Ruler-Override-Namespace-Protection: kurnik-platform' -H 'Content-Type: application/yaml' \
    --data-binary "${defaults/up == 0/vector(0) > 1}")
  [[ $code == 403 ]] && pass "tenant-a cannot change the default rules, even with the override header" || fail "tenant-a changed default rules: $code"
  code=$(status tenant-a "$pa" DELETE /prometheus/config/v1/rules/kurnik-platform \
    -H 'X-Mimir-Ruler-Override-Namespace-Protection: kurnik-platform')
  [[ $code == 403 ]] && pass "tenant-a cannot delete the default rules" || fail "tenant-a deleted default rules: $code"
  code=$(status tenant-a "$pa" GET /prometheus/config/v1/rules)
  [[ $code == 200 ]] && grep -q KurnikNodeDown "$out" && pass "tenant-a reads its default rules" || fail "tenant-a does not see default rules: $code"
fi

echo "== limits"
# tenant-b has max_global_series_per_user: 20 in overrides.yaml.
code=$(push tenant-b "$pb" b-burst 0 40)
[[ $code =~ ^(200|4..)$ ]] && grep -q 'per-user series limit' "$out" &&
  pass "tenant-b over its series limit is refused ($code)" || fail "tenant-b over its series limit: $code $(head -c 300 "$out")"
code=$(push tenant-a "$pa" a-burst 0 40)
accepted "$code" && pass "tenant-a is not affected by tenant-b's limit" || fail "tenant-a burst: $code $(head -c 300 "$out")"

echo
if ((failures > 0)); then
  echo "$failures of $checks checks failed"
  exit 1
fi
echo "all $checks checks passed"
