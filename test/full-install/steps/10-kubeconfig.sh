#!/usr/bin/env bash
# Step 10: into the cluster.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
kubectl -n tenant-team-a get secret web-kubeconfig >/dev/null || skip "no kubeconfig Secret of cluster web"
kubectl -n tenant-team-a get secret web-kubeconfig -o jsonpath='{.data.value}' | (umask 077; base64 -d > web.kubeconfig)
expect "mode of web.kubeconfig" 600 "$(stat -c %a web.kubeconfig)"
KUBECONFIG=web.kubeconfig timeout 90 kubectl get nodes || echo "kubectl get nodes failed; route: $(ip route get 198.51.100.20 | head -n 1)"
expect "nodes Ready" "$WEB_NODES of $WEB_NODES" \
  "$(KUBECONFIG=web.kubeconfig timeout 90 kubectl get nodes --no-headers | awk '$2 == "Ready" { r++ } END { print r + 0 " of " NR }')"
exit 0
