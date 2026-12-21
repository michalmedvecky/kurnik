#!/usr/bin/env bash
# install.md step 13: the tenant's metrics (promq is in lib.sh, copied from the page).
set -u
. ~/kurnik-install/lib.sh
want=$'apiserver 1\ncadvisor 3\nkube-state-metrics 1\nkubelet 3\nnode-exporter 3'
start=$(date +%s)
for _ in $(seq 40); do   # DEVIATION: the page says "a few minutes"; try for 10
  got=$(promq team-a 'sum by (job) (up)' 2>&1 | jq -r '.data.result[] | "\(.metric.job) \(.value[1])"' 2>/dev/null | sort)
  [ "$got" = "$want" ] && break; sleep 15
done
echo "after $(($(date +%s)-start)) s:"; echo "$got"
if [ "$got" = "$want" ]; then ok "the five jobs with their counts"; else
  bad "jobs" "$(tr '\n' ',' <<<"$want")" "$(tr '\n' ',' <<<"$got")"
  promq team-a up 2>&1 | head -c 400; echo
  KUBECONFIG=~/kurnik-install/web.kubeconfig kubectl -n kurnik-monitoring get pods 2>&1 | head
  docker ps --filter publish=30443 --format '{{.Names}} {{.Ports}}'
fi
m=$(promq team-a 'sum by (pod) (container_memory_working_set_bytes{namespace="default"})' | jq -c '.data.result[]'); echo "$m" | head -5
has "memory by pod shows hello" '"pod":"hello-' "$m"
m=$(promq team-a 'sum by (instance) (rate(node_cpu_seconds_total{mode!="idle"}[5m]))' | jq -c '.data.result[]'); echo "$m" | head -5
eq "CPU by instance, one per node" 3 "$(grep -c . <<<"$m")"
o=$(kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up" \
  --as owner-a --as-group team-a-admins 2>&1 | head -c 100); echo "$o"
has "a member of team-a-admins gets data" '"status":"success"' "$o"
o=$(kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up" \
  --as someone --as-group team-b-admins 2>&1 | head -c 300); echo "$o"
has "a member of team-b-admins is refused" Forbidden "$o"
