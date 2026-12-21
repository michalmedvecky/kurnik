#!/usr/bin/env bash
# Step 13: the tenant's metrics.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
[ -s web.kubeconfig ] || skip "cluster web cannot be reached"
want="apiserver 1
cadvisor $WEB_NODES
kube-state-metrics 1
kubelet $WEB_NODES
node-exporter $WEB_NODES"
jobs_up() { promq team-a 'sum by (job) (up)' 2>/dev/null | jq -r '.data.result[] | "\(.metric.job) \(.value[1])"' 2>/dev/null | sort; }
all_up() { [ "$(jobs_up)" = "$want" ]; }
if until_ok 600 all_up; then ok "five jobs, after $WAITED s:"; jobs_up
else
  bad "jobs, expected '$(paste -sd, <<<"$want")', got '$(jobs_up | paste -sd,)'"
  promq team-a up 2>&1 | head -c 300; echo
  KUBECONFIG=web.kubeconfig timeout 60 kubectl -n kurnik-monitoring get pods 2>&1 | head -n 15
fi
q1='sum by (pod) (container_memory_working_set_bytes{namespace="default"})'
q2='sum by (instance) (rate(node_cpu_seconds_total{mode!="idle"}[5m]))'
series() { promq team-a "$1" | jq '.data.result | length'; }
hello_seen() { promq team-a "$q1" | jq -e '[.data.result[].metric.pod // "" | select(startswith("hello-"))] | length > 0' >/dev/null; }
rate_seen() { [ "$(series "$q2")" = "$WEB_NODES" ]; }
if until_ok 180 hello_seen; then ok "memory of the pods in default:"; else bad "memory query, expected a series of the pod hello-..., got:"; fi
promq team-a "$q1" | jq -c '.data.result[]'
if until_ok 300 rate_seen; then ok "CPU rate of $WEB_NODES nodes:"; else bad "CPU query, expected $WEB_NODES series, got:"; fi
promq team-a "$q2" | jq -c '.data.result[]'

o=$(kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up" \
  --as owner-a --as-group team-a-admins 2>&1 | head -c 100)
if grep -q '"status":"success"' <<<"$o"; then ok "an owner reads: $o"; else bad "query as an owner, expected data, got '$o'"; fi
o=$(kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up" \
  --as someone --as-group team-b-admins 2>&1); rc=$?
if [ $rc -ne 0 ] && grep -q Forbidden <<<"$o"; then ok "another tenant's owner: $(head -c 250 <<<"$o")"
else bad "query as another tenant's owner, expected Forbidden, got '$(head -c 250 <<<"$o")'"; fi
exit 0
