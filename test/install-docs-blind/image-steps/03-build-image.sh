#!/usr/bin/env bash
# install.md step 6: build the node image.
set -u
mkdir -p ~/logs
OUT=~/kurnik-image/node-v1.36.7.qcow2
cat > ~/build-node-image.sh <<'EOF'
cd ~/src/kurnik
mkdir -p ~/kurnik-image
KUBERNETES_VERSION=v1.36.7 BUILD=$HOME/kurnik-image/build-$(date +%s) \
  test/nested/node-image.sh ~/kurnik-image/node-v1.36.7.qcow2
EOF
build() {   # DEVIATION: sg gives this shell the group kvm; a new login would do it too
  sg kvm -c "bash $HOME/build-node-image.sh" >"$1" 2>&1 </dev/null
}
start=$(date +%s)
if ! build ~/logs/node-image-1.log; then
  echo "CHECK FAILED: node image build with the prerequisites the page names; after $((($(date +%s)-start)/60)) min:"
  tail -30 ~/logs/node-image-1.log
  # DEVIATION: a second attempt with packages image-builder commonly needs; the page does not name them.
  echo "retrying once with unzip, python3-pip, openssl, rsync, cpu-checker installed as well"
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y unzip python3-pip openssl rsync cpu-checker >~/logs/apt-extra.log 2>&1 \
    || tail -20 ~/logs/apt-extra.log
  start=$(date +%s)
  build ~/logs/node-image-2.log || { echo "CHECK FAILED: second build"; tail -40 ~/logs/node-image-2.log; exit 1; }
  echo "note: the second build passed, so the page's list of prerequisites is not complete (or the first failure was transient)"
fi
echo "build took $((($(date +%s)-start)/60)) minutes"
if [ -s "$OUT" ] && qemu-img info "$OUT" | grep -q 'file format: qcow2'; then
  echo "CHECK OK: node image is a qcow2"; ls -lh "$OUT"; qemu-img info "$OUT" | grep -E 'format|size'
else
  echo "CHECK FAILED: node image, expected a qcow2 at $OUT, got: $(ls -l ~/kurnik-image 2>&1 | tail -5)"; exit 1
fi
