#!/usr/bin/env bash
# Builds the kurnik appliance: a qcow2 disk image to import into Proxmox VE
# (proposal 0002). Usage:
#
#   appliance/build.sh VERSION OUTPUT-DIR
#
# Writes OUTPUT-DIR/kurnik-appliance-VERSION.qcow2, its .sha256 and the
# SBOMs. Needs Linux with KVM, qemu-system-x86, qemu-utils, cloud-image-utils
# (cloud-localds), e2fsprogs, Docker, Go and git. Runs as a normal user.
#
# How (spike S10, report dev-docs/spikes/reports/s10-2026-12-21.md):
#   1. The pinned Ubuntu 24.04 cloud image, checked, resized to OS_DISK_SIZE.
#   2. Here: kurnik, kind, kubectl, clusterctl; the operator, patched CAPMOX
#      and kind node images, saved as archives. All of it, with
#      appliance/rootfs and appliance/guest/install.sh, goes onto a payload
#      disk.
#   3. One boot of the image in QEMU with a NoCloud seed: install.sh installs
#      the packages, copies the payload in and cleans up, then the VM powers
#      off. (virt-customize alone has no network for apt; S10.)
#   4. qemu-img convert -c to the compressed qcow2.
set -euo pipefail

VERSION="${1:?usage: build.sh VERSION OUTPUT-DIR}"
OUT="${2:?usage: build.sh VERSION OUTPUT-DIR}"
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(dirname "$here")"
# shellcheck source=appliance/versions.env
. "$here/versions.env"
BUILD="${BUILD:-$(mktemp -d /tmp/kurnik-appliance-XXXXXX)}"
SYFT="${SYFT:-$(command -v syft || true)}"
BUILD_TIMEOUT="${BUILD_TIMEOUT:-1200}"

step() { printf '\n==> %s\n' "$*"; }
mkdir -p "$OUT" "$BUILD"/payload/{bin,images,tools,out}
OUT="$(cd "$OUT" && pwd)"
payload="$BUILD/payload"
operator_image="ghcr.io/michalmedvecky/kurnik-operator:$VERSION"

step "Ubuntu cloud image"
base="$BUILD/base.img"
curl -fsSLo "$base" "$UBUNTU_IMAGE_URL"
echo "$UBUNTU_IMAGE_SHA256  $base" | sha256sum -c -
qemu-img convert -O qcow2 "$base" "$BUILD/os.qcow2"
rm "$base"
qemu-img resize -q "$BUILD/os.qcow2" "$OS_DISK_SIZE"

step "kurnik, kind, kubectl, clusterctl"
(cd "$repo" && CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$VERSION" \
  -o "$payload/bin/kurnik" ./cmd/kurnik)
GOBIN="$payload/bin" CGO_ENABLED=0 go install "sigs.k8s.io/kind@$KIND_VERSION"
curl -fsSLo "$payload/bin/kubectl" "https://dl.k8s.io/release/$KUBECTL_VERSION/bin/linux/amd64/kubectl"
echo "$(curl -fsSL "https://dl.k8s.io/release/$KUBECTL_VERSION/bin/linux/amd64/kubectl.sha256")  $payload/bin/kubectl" |
  sha256sum -c -
curl -fsSLo "$payload/bin/clusterctl" \
  "https://github.com/kubernetes-sigs/cluster-api/releases/download/$CLUSTERCTL_VERSION/clusterctl-linux-amd64"
echo "$CLUSTERCTL_SHA256  $payload/bin/clusterctl" | sha256sum -c -
chmod 0755 "$payload"/bin/*
"$payload/bin/kurnik" version

step "Images: operator, patched CAPMOX, kind node"
# kind's default node image, pinned by digest in kind's source.
kind_image="$(sed -n 's/^const Image = "\(.*\)"$/\1/p' \
  "$(go env GOMODCACHE)/sigs.k8s.io/kind@$KIND_VERSION/pkg/apis/config/defaults/image.go")"
[ -n "$kind_image" ] || { echo "could not read kind's default node image" >&2; exit 1; }
make -C "$repo" docker-build IMG="$operator_image"
git clone -q --depth 1 --branch "$CAPMOX_REF" https://github.com/ionos-cloud/cluster-api-provider-proxmox "$BUILD/capmox"
[ "$(git -C "$BUILD/capmox" rev-parse HEAD)" = "$CAPMOX_COMMIT" ] ||
  { echo "CAPMOX $CAPMOX_REF is not commit $CAPMOX_COMMIT any more" >&2; exit 1; }
git -C "$BUILD/capmox" apply "$repo"/patches/capmox-"$CAPMOX_REF"/*.patch
docker build -q -t "$CAPMOX_IMAGE" "$BUILD/capmox"
docker pull -q "$kind_image"
# Saved by tag: a digest reference does not survive docker save and load, and
# kind would pull it again. kurnik init gets the tag ($KIND_NODE_IMAGE).
kind_tag="${kind_image%@*}"
docker tag "$kind_image" "$kind_tag"
docker save -o "$payload/images/operator.tar" "$operator_image"
docker save -o "$payload/images/capmox.tar" "$CAPMOX_IMAGE"
docker save -o "$payload/images/kind-node.tar" "$kind_tag"
ls -lh "$payload/images"

cat >"$payload/appliance.env" <<EOF
# kurnik appliance $VERSION: what this image ships. Read by the appliance's
# units and by kurnik setup.
KURNIK_VERSION=$VERSION
KURNIK_OPERATOR_IMAGE=$operator_image
KURNIK_CAPMOX_IMAGE=$CAPMOX_IMAGE
KIND_NODE_IMAGE=$kind_tag
EOF
cp -R "$here/rootfs" "$payload/rootfs"
cp "$here/guest/install.sh" "$payload/install.sh"
[ -n "$SYFT" ] && cp "$SYFT" "$payload/tools/syft"

step "Payload disk"
size_mib=$(($(du -sm "$payload" | cut -f1) * 12 / 10 + 512))
truncate -s "${size_mib}M" "$BUILD/payload.raw"
mkfs.ext4 -q -L kpayload -d "$payload" "$BUILD/payload.raw"

step "Build boot (packages, payload, clean-up)"
cat >"$BUILD/user-data" <<'EOF'
#cloud-config
users: []
runcmd:
  - [sh, -c, "mkdir -p /mnt/payload && mount LABEL=kpayload /mnt/payload && bash /mnt/payload/install.sh /mnt/payload 2>&1 | tee /mnt/payload/out/install.log >/dev/ttyS0; sync; umount /mnt/payload; poweroff"]
EOF
printf 'instance-id: kurnik-appliance-build\nlocal-hostname: kurnik-appliance\n' >"$BUILD/meta-data"
cloud-localds "$BUILD/seed.iso" "$BUILD/user-data" "$BUILD/meta-data"
start=$SECONDS
timeout "$BUILD_TIMEOUT" qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m 4096 \
  -nographic -serial "file:$BUILD/build-serial.log" -monitor none \
  -device virtio-scsi-pci,id=scsi \
  -drive if=none,id=os,file="$BUILD/os.qcow2",format=qcow2,discard=unmap \
  -device scsi-hd,drive=os,bootindex=0 \
  -drive if=virtio,file="$BUILD/payload.raw",format=raw \
  -drive if=virtio,file="$BUILD/seed.iso",format=raw,readonly=on \
  -nic user,model=virtio-net-pci ||
  { tail -n 60 "$BUILD/build-serial.log"; echo "the build VM did not finish" >&2; exit 1; }
echo "build boot took $((SECONDS - start)) s"
# install.sh's output is on the payload disk (the serial console may drop
# lines); its last line says whether it got through.
debugfs -R "dump /out/install.log $BUILD/install.log" "$BUILD/payload.raw" 2>/dev/null || true
if ! grep -q KURNIK-BUILD-OK "$BUILD/install.log" 2>/dev/null; then
  if [ -s "$BUILD/install.log" ]; then
    echo "--- install.sh output, last 100 lines"
    tail -n 100 "$BUILD/install.log"
  else
    echo "--- install.sh did not run (payload disk not mounted?); serial console:"
    grep -av '^\s*$' "$BUILD/build-serial.log" | grep -aiE 'runcmd|mount|payload|error|fail' | tail -n 40
  fi
  echo "install.sh failed in the build VM; whole log: $BUILD/build-serial.log" >&2
  exit 1
fi
grep -E 'setup wizard' "$BUILD/install.log" || true

step "Compressed qcow2, checksum, SBOMs"
name="kurnik-appliance-$VERSION"
qemu-img convert -c -O qcow2 "$BUILD/os.qcow2" "$OUT/$name.qcow2"
(cd "$OUT" && sha256sum "$name.qcow2" >"$name.qcow2.sha256")
if [ -n "$SYFT" ]; then
  # The OS SBOM was written inside the build VM onto the payload disk.
  debugfs -R "dump /out/sbom-os.spdx.json $BUILD/sbom-os.spdx.json" "$BUILD/payload.raw" 2>/dev/null
  mkdir -p "$BUILD/sbom"
  mv "$BUILD/sbom-os.spdx.json" "$BUILD/sbom/os.spdx.json"
  for img in operator capmox kind-node; do
    "$SYFT" scan -q "docker-archive:$payload/images/$img.tar" -o spdx-json="$BUILD/sbom/$img.spdx.json"
  done
  tar -C "$BUILD/sbom" -czf "$OUT/$name.sbom.tar.gz" .
fi
cp "$payload/appliance.env" "$OUT/$name.env"
ls -lh "$OUT"
