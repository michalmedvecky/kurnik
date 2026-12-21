#!/usr/bin/env bash
# install.md step 10: get into the cluster.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
umask 077     # DEVIATION: so the file is never readable by others, not even before the chmod
kubectl -n tenant-team-a get secret web-kubeconfig -o jsonpath='{.data.value}' | base64 -d > web.kubeconfig
chmod 600 web.kubeconfig
[ -s web.kubeconfig ] || { bad "web.kubeconfig" "a kubeconfig" "an empty file"; exit 1; }
KUBECONFIG=web.kubeconfig kubectl get nodes || { bad "kubectl get nodes" "an answer" "an error"; ip route get 198.51.100.20; exit 1; }
eq "nodes Ready" 3 "$(KUBECONFIG=web.kubeconfig kubectl get nodes --no-headers | awk '$2 == "Ready"' | wc -l)"
eq "nodes in all" 3 "$(KUBECONFIG=web.kubeconfig kubectl get nodes --no-headers | wc -l)"
