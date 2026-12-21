#!/usr/bin/env bash
# install.md step 6: import the node image (built on another machine, copied here).
set -u
. ~/kurnik-install/lib.sh; . ~/kurnik-install/pve.sh
IMG=~/kurnik-image/node-v1.36.7.qcow2
[ -s "$IMG" ] || { bad "node image" "$IMG" "missing"; exit 1; }
ls -lh "$IMG" | awk '{print $5, $9}'
cd ~/kurnik-install || exit 1
kurnik image import --environment environment.yaml --token-file token \
  --file ~/kurnik-image/node-v1.36.7.qcow2 --kubernetes-version v1.36.7 \
  --vmid 7001 --import-storage local >~/logs/import.log 2>&1
rc=$?; tail -20 ~/logs/import.log
[ $rc = 0 ] || { bad "kurnik image import" "exit 0" "exit $rc"; exit 1; }

got=$(pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid == 7001) |
  "\(.name) template=\(.template) \(.tags | split(";") | (index("kurnik-node-image") != null) and (index("kube-v1.36.7") != null))"')
eq "template 7001" "kurnik-ubuntu-2404-kube-v1.36.7 template=1 true" "$got"
[ -n "$got" ] || exit 1
