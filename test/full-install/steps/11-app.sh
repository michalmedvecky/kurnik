#!/usr/bin/env bash
# Step 11: an app with a volume and a load balancer.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
[ -s web.kubeconfig ] && KUBECONFIG=web.kubeconfig timeout 60 kubectl get nodes >/dev/null || skip "cluster web cannot be reached"
KUBECONFIG=web.kubeconfig kubectl apply -f ~/src/kurnik/docs/examples/hello.yaml || skip "kubectl apply of hello.yaml"
if KUBECONFIG=web.kubeconfig kubectl wait pvc/hello --for=jsonpath='{.status.phase}'=Bound --timeout=5m; then ok "claim Bound"
else bad "claim hello, expected Bound within 5 minutes"; KUBECONFIG=web.kubeconfig kubectl describe pvc hello | tail -n 8 | cut -c1-300; fi
if KUBECONFIG=web.kubeconfig kubectl rollout status deploy/hello --timeout=5m; then ok "deployment hello rolled out"
else bad "deployment hello, expected it rolled out within 5 minutes"; KUBECONFIG=web.kubeconfig kubectl describe pods -l app=hello | tail -n 10 | cut -c1-300; fi
t=$SECONDS
KUBECONFIG=web.kubeconfig kubectl wait svc/hello --for=jsonpath='{.status.loadBalancer.ingress[0].ip}' --timeout=10m; echo "address after $((SECONDS - t)) s"
kubectl get helmreleaseproxies -A 2>&1 | cut -c1-160
KUBECONFIG=web.kubeconfig kubectl get pvc,svc hello
expect "EXTERNAL-IP" 198.51.100.200 "$(KUBECONFIG=web.kubeconfig kubectl get svc hello -o jsonpath='{.status.loadBalancer.ingress[0].ip}')"
a=$(curl -s --retry 10 --retry-all-errors --retry-delay 3 http://198.51.100.200/)
if grep -q '^hello from kurnik, /dev/sd' <<<"$a"; then ok "the app answers: $a"
else bad "the app, expected 'hello from kurnik, /dev/sd<x> ...', got '$(head -c 200 <<<"$a")'"; fi
# DEVIATION: the page names the volume without a command.
c=$(kubectl -n tenant-team-a get cluster web -o jsonpath='{.metadata.annotations.kurnik\.run/controller-vmid}')
v=$(pve nodes/pve/storage/ci-thin/content | jq -r '.data[].volid' | grep "vm-$c-pvc-")
if [ -n "$c" ] && [ -n "$v" ]; then ok "volume on Proxmox: $v"; else bad "volume, expected vm-$c-pvc-... on ci-thin, got none"; fi
exit 0
