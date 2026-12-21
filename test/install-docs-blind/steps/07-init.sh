#!/usr/bin/env bash
# install.md step 7: install the management cluster.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
init() {
  kurnik init --environment environment.yaml --token-file token \
    --operator-image kurnik-operator:dev \
    --capmox-image capmox:v0.9.2-kurnik.3 --load-images \
    --monitoring-address 192.0.2.1
}
diag() {
  kubectl get proxmoxenvironment lab -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.message}{"\n"}{end}' 2>&1 | cut -c1-300
  kubectl get pods -A --no-headers 2>&1 | awk '$4 != "Running" && $4 != "Completed"' | head -15
  kubectl get events -A --field-selector type=Warning --sort-by=.lastTimestamp 2>&1 | tail -10 | cut -c1-300
  kubectl -n kurnik-system logs deploy/kurnik-controller-manager --tail=15 2>&1 | cut -c1-300
}
start=$(date +%s)
init >~/logs/init-1.log 2>&1 </dev/null; rc=$?; log=~/logs/init-1.log
if [ $rc != 0 ]; then
  bad "kurnik init" "exit 0" "exit $rc"; tail -25 $log; diag
  echo "running it again once with the same options (the page: safe)"
  init >~/logs/init-2.log 2>&1 </dev/null; rc=$?; log=~/logs/init-2.log
fi
echo "took $((($(date +%s)-start)/60)) minutes; last lines:"; tail -15 $log | cut -c1-400
[ $rc = 0 ] || { bad "kurnik init, second run" "exit 0" "exit $rc"; diag; exit 1; }
has "kurnik init ends as described" "kurnik is installed (installation " "$(tail -5 $log)"
if grep -qE 'kurnik-[a-z0-9]{5}-platform@pve' $log; then ok "it names the platform user"; else bad "platform user" "kurnik-<ID>-platform@pve in the output" "not found"; fi

echo "--- check"
eq "current context" kind-kurnik "$(kubectl config current-context)"
kubectl get proxmoxenvironment,clusterclass -A
c=$(kubectl get proxmoxenvironment lab -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}{"\n"}'); echo "$c"
for t in Ready FirewallOn PackagesSupported; do has "environment $t" "$t=True" " $c"; done
id=$(kubectl -n kurnik-system get configmap kurnik-installation -o jsonpath='{.data.id}{"\n"}')
if [[ "$id" =~ ^[a-z0-9]{5}$ ]]; then ok "installation ID $id"; echo "$id" > installation-id; else bad "installation ID" "five characters a-z0-9" "$id"; fi
for v in 0.1.0 0.2.0 0.3.0; do has "class standard-v$v" "standard-v$v" "$(kubectl get clusterclass -A --no-headers 2>&1)"; done
notready() { kubectl get pods -A --no-headers | awk '$4 != "Completed" { split($3, r, "/"); if ($4 != "Running" || r[1] != r[2]) print }'; }
p=$(notready)
if [ -n "$p" ]; then   # DEVIATION: the page does not say how long pods may need after init; wait up to 10 minutes
  echo "right after init these pods were not ready:"; echo "$p" | head -15
  for _ in $(seq 40); do sleep 15; p=$(notready); [ -z "$p" ] && break; done
fi
if [ -z "$p" ]; then ok "every pod is Running and ready"; else bad "pods not ready" "none" "$(echo "$p" | head -10)"; diag; fi
