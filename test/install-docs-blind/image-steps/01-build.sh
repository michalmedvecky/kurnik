#!/usr/bin/env bash
# Step 6, the node image build only.
set -u
mkdir -p ~/logs
OUT=~/kurnik-image/node-v1.36.7.qcow2
cd ~/src/kurnik || { echo "CHECK FAILED: no ~/src/kurnik"; exit 1; }
mkdir -p ~/kurnik-image
start=$(date +%s)
# DEVIATION: "log out and in" for the group kvm is not possible in an unattended script;
# `sg kvm` starts the build with the group active.
# shellcheck disable=SC2016 # expanded by the inner shell
timeout 3h sg kvm -c 'test -r /dev/kvm -a -w /dev/kvm || { echo "no access to /dev/kvm"; exit 1; }
KUBERNETES_VERSION=v1.36.7 BUILD=$HOME/kurnik-image/build-$(date +%s) \
  test/nested/node-image.sh ~/kurnik-image/node-v1.36.7.qcow2' >~/logs/node-image.log 2>&1
rc=$?
echo "the build took $((($(date +%s) - start) / 60)) minutes, exit code $rc"
if [ $rc -ne 0 ]; then
  tail -n 40 ~/logs/node-image.log
  echo "CHECK FAILED: node image build, expected exit code 0, got $rc"; exit 1
fi
if [ -s "$OUT" ] && [ "$(qemu-img info --output=json "$OUT" | jq -r .format)" = qcow2 ]; then
  echo "CHECK OK: $OUT is a qcow2 image, $(du -h "$OUT" | cut -f1)"
else
  tail -n 20 ~/logs/node-image.log
  echo "CHECK FAILED: image, expected a qcow2 file at $OUT, got: $(ls -l ~/kurnik-image 2>&1)"; exit 1
fi
exit 0
