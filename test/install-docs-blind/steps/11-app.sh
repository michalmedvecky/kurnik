#!/usr/bin/env bash
# install.md step 11: an app with a volume and a load balancer address.
set -u
. ~/kurnik-install/lib.sh; . ~/kurnik-install/pve.sh
cd ~/kurnik-install || exit 1
KUBECONFIG=web.kubeconfig kubectl apply -f ~/src/kurnik/docs/examples/hello.yaml || exit 1
KUBECONFIG=web.kubeconfig kubectl wait pvc/hello --for=jsonpath='{.status.phase}'=Bound --timeout=5m \
  || { bad "claim hello" Bound "not in 5m"; KUBECONFIG=web.kubeconfig kubectl describe pvc hello | tail -12; }
KUBECONFIG=web.kubeconfig kubectl rollout status deploy/hello --timeout=5m \
  || { bad "deployment hello" "rolled out" "not in 5m"; KUBECONFIG=web.kubeconfig kubectl describe pod -l app=hello | tail -20 | cut -c1-300; }
KUBECONFIG=web.kubeconfig kubectl get pvc,svc hello
eq "claim" Bound "$(KUBECONFIG=web.kubeconfig kubectl get pvc hello -o jsonpath='{.status.phase}')"
eq "EXTERNAL-IP" 198.51.100.200 "$(KUBECONFIG=web.kubeconfig kubectl get svc hello -o jsonpath='{.status.loadBalancer.ingress[0].ip}')"
a=$(curl -s --retry 10 --retry-all-errors --retry-delay 3 http://198.51.100.200/); echo "$a"
has "the app answers" "hello from kurnik, /dev/sd" "$a"
# The volume on Proxmox; the annotation with the controller VMID is described only in the quick start.
c=$(kubectl -n tenant-team-a get cluster web -o jsonpath='{.metadata.annotations.kurnik\.run/controller-vmid}')
has "volume on ci-thin" "vm-$c-pvc-" "$(pve nodes/pve/storage/ci-thin/content | jq -r '.data[].volid' | tr '\n' ' ')"
