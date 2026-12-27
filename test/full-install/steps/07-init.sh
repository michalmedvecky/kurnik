#!/usr/bin/env bash
# Step 7: the management cluster.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
# A released CLI brings its own images.
images=(--operator-image kurnik-operator:dev --capmox-image "$CAPMOX_IMAGE" --load-images)
[ -z "${RELEASE:-}" ] || images=()
init() {
  timeout 45m kurnik init --environment environment.yaml --token-file token \
    "${images[@]}" --monitoring-address 192.0.2.1
}
if ! logged init init; then
  bad "kurnik init, expected 'kurnik is installed', got a failure (above)"
  kubectl get pods -A --no-headers 2>/dev/null | grep -v -E 'Running|Completed' | head -n 10
  warnings
  echo "running it again once with the same options, which the page calls safe"
  logged init init || die "kurnik init failed twice"
fi
echo "kurnik init took $((SECONDS / 60)) minutes; the end of its output:"
tail -n 8 ~/logs/init.log | cut -c1-300
ID=$(grep -oE 'kurnik is installed \(installation [a-z0-9]{5}\)' ~/logs/init.log | grep -oE '[a-z0-9]{5}\)$' | tr -d ')')
cm=$(kubectl -n kurnik-system get configmap kurnik-installation -o jsonpath='{.data.id}{"\n"}')
if [ -n "$ID" ]; then expect "installation ID in the configmap" "$ID" "$cm"
else bad "last line of kurnik init, expected 'kurnik is installed (installation <ID>)', got '$(tail -n 1 ~/logs/init.log)'"; ID=$cm; fi
[ -n "$ID" ] || die "installation ID, expected five characters, got none"
echo "$ID" > installation-id
if grep -q "kurnik-$ID-platform@pve" ~/logs/init.log; then ok "init names the platform user kurnik-$ID-platform@pve"
else bad "output of init, expected the platform user kurnik-$ID-platform@pve, got no such line"; fi

expect "current context" kind-kurnik "$(kubectl config current-context)"
kubectl get proxmoxenvironment,clusterclass -A
classes=$(cd ~/src/kurnik/classes/standard && basename -s .yaml -- standard-v*.yaml | sort -V)
[ "$(tail -n 1 <<<"$classes")" = "$CLASS" ] || bad "the page's class, expected the newest, $(tail -n 1 <<<"$classes"), got $CLASS"
for c in $classes; do
  if kubectl -n kurnik-system get clusterclass $c >/dev/null; then ok "class $c"; else bad "class $c, expected it listed, got none"; fi
done
conds=$(kubectl get proxmoxenvironment lab -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}{"\n"}')
for c in Ready FirewallOn PackagesSupported; do
  case " $conds" in *" $c=True "*) ok "environment $c=True";; *) bad "environment conditions, expected $c=True, got '$conds'";; esac
done
notready() {
  kubectl get pods -A --no-headers | awk '$4 != "Completed" { split($3, r, "/"); if ($4 != "Running" || r[1] != r[2]) print }'
}
pods_ready() { local o; o=$(notready 2>&1); [ -z "$o" ]; }
if until_ok 600 pods_ready; then ok "all pods run, after another $WAITED s"
else bad "pods, expected none unready within 10 minutes, got:"; notready; warnings; fi
exit 0
