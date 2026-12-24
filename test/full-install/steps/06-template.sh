#!/usr/bin/env bash
# Step 6 without the build: import the node image.
set -u
. ~/kurnik-install/lib.sh
[ -s ~/kurnik-image/node-$KUBE.qcow2 ] || die "node image, expected ~/kurnik-image/node-$KUBE.qcow2, got none"
cd ~/kurnik-install || exit 1
logged image-import timeout 60m kurnik image import --environment environment.yaml --token-file token \
  --file ~/kurnik-image/node-$KUBE.qcow2 --kubernetes-version $KUBE \
  --vmid 7001 --import-storage local || die "kurnik image import"
tail -n 5 ~/logs/image-import.log
want="kurnik-ubuntu-2404-kube-$KUBE template=1 true"   # page: repeat for up to a minute
listed() { [ "$(pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid == 7001) |
  "\(.name) template=\(.template) \(.tags | split(";") | (index("kurnik-node-image") != null) and (index("kube-'"$KUBE"'") != null))"')" = "$want" ]; }
until_ok 60 listed && echo "listed after $WAITED s"
expect "template 7001" "$want" \
  "$(pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid == 7001) |
  "\(.name) template=\(.template) \(.tags | split(";") | (index("kurnik-node-image") != null) and (index("kube-'"$KUBE"'") != null))"')"
exit 0
