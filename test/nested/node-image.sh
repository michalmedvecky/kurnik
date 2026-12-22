#!/usr/bin/env bash
# Builds the kurnik node image (decision 0020) with image-builder's qemu
# cloud-image target, as docs/poc-quickstart.md does, and writes it
# compressed to $1 (qcow2). Needs KVM, qemu, xorriso, python3-venv, git, make.
set -euo pipefail

OUT="${1:?usage: node-image.sh OUTPUT.qcow2}"
IMAGE_BUILDER_REF="${IMAGE_BUILDER_REF:-v0.1.55}"
KUBERNETES_VERSION="${KUBERNETES_VERSION:-v1.36.7}"
BUILD="${BUILD:-/mnt/kurnik-image}"

series="${KUBERNETES_VERSION%.*}"
mkdir -p "$BUILD"
git clone -q --depth 1 --branch "$IMAGE_BUILDER_REF" https://github.com/kubernetes-sigs/image-builder "$BUILD/image-builder"
cd "$BUILD/image-builder/images/capi"
# image-builder pulls kubeadm's images with a v1beta3 configuration, which
# kubeadm 1.37 no longer reads. Its main branch has v1beta4, for 1.31 and later.
config=ansible/roles/kubernetes/templates/etc/kubeadm.yml
sed -i 's|kubeadm.k8s.io/v1beta3|kubeadm.k8s.io/v1beta4|' "$config"
grep -q 'kubeadm.k8s.io/v1beta4' "$config"
# image-builder needs a newer Ansible than the runner's: give it its own.
python3 -m venv "$BUILD/venv"
export PATH="$BUILD/venv/bin:$PWD/.local/bin:$HOME/.local/bin:$PATH"
pip install -q "ansible-core==$(sed -n 's/^_version_ansible_core="\(.*\)"$/\1/p' hack/utils.sh)"
export PACKER_FLAGS="--var kubernetes_semver=$KUBERNETES_VERSION --var kubernetes_series=$series \
  --var kubernetes_deb_version=${KUBERNETES_VERSION#v}-1.1 --var kubernetes_rpm_version=${KUBERNETES_VERSION#v} \
  --var accelerator=kvm --var disk_size=20480 --var extra_debs=qemu-guest-agent \
  --var output_directory=$BUILD/out"
export PACKER_LOG=0
make build-qemu-ubuntu-2404-cloudimg 2>&1 | tee "$BUILD/build.log"
qemu-img convert -c -p -O qcow2 "$BUILD/out/ubuntu-2404-kube-$KUBERNETES_VERSION" "$OUT"
ls -lh "$OUT"
