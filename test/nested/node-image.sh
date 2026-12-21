#!/usr/bin/env bash
# Spike S7: a Flatcar node image by image-builder, from Flatcar's own Proxmox
# VE image (its OEM part has the guest agent) instead of an ISO install.
set -euo pipefail
OUT="${1:?usage: node-image.sh OUTPUT.qcow2}"
IMAGE_BUILDER_REF="${IMAGE_BUILDER_REF:-v0.1.55}"
KUBERNETES_VERSION="${KUBERNETES_VERSION:-v1.36.7}"
BUILD="${BUILD:-/mnt/kurnik-image}"
series="${KUBERNETES_VERSION%.*}"
mkdir -p "$BUILD/seed"
base=https://stable.release.flatcar-linux.net/amd64-usr/current
FLATCAR_VERSION="$(curl -fsSL $base/version.txt | sed -n 's/^FLATCAR_VERSION=//p')"
export FLATCAR_VERSION FLATCAR_CHANNEL=stable
echo "Flatcar stable $FLATCAR_VERSION"
img="$BUILD/flatcar.img"
u="https://stable.release.flatcar-linux.net/amd64-usr/$FLATCAR_VERSION/flatcar_production_proxmoxve_image.img"
if curl -fsSL -o "$img" "$u"; then echo "base: $u"
elif curl -fsSL -o "$img.bz2" "$u.bz2"; then echo "base: $u.bz2"; bunzip2 "$img.bz2"
else echo "no Proxmox VE image of $FLATCAR_VERSION"; exit 1; fi
qemu-img info "$img"

git clone -q --depth 1 --branch "$IMAGE_BUILDER_REF" https://github.com/kubernetes-sigs/image-builder "$BUILD/image-builder"
cd "$BUILD/image-builder/images/capi"
# Flatcar's Proxmox VE image runs afterburn, which leaves the cidata drive
# mounted under /tmp; image-builder's cleanup of /tmp then fails (busy).
python3 - <<'PY'
p = "ansible/roles/sysprep/tasks/main.yml"
s = open(p).read()
a = "- name: Find temp files\n"
assert s.count(a) == 1
open(p, "w").write(s.replace(a, """- name: Unmount what afterburn left in /tmp
  ansible.builtin.shell: findmnt -rno TARGET | grep '^/tmp/afterburn' | xargs -r umount
  changed_when: true

""" + a))
PY
python3 -m venv "$BUILD/venv"
export PATH="$BUILD/venv/bin:$PWD/.local/bin:$HOME/.local/bin:$PATH"
pip install -q "ansible-core==$(sed -n 's/^_version_ansible_core="\(.*\)"$/\1/p' hack/utils.sh)"
PASSWORD="$(openssl rand -hex 12)"
HASH="$(openssl passwd -6 "$PASSWORD")"
python3 - "$HASH" "$BUILD/seed/user-data" <<'PY'
import json, sys
c = json.load(open("packer/files/flatcar/ignition/bootstrap-pass-auth.json"))
c["passwd"]["users"][0]["passwordHash"] = sys.argv[1]
# Newer sshd defaults of Flatcar refuse passwords; only for the build.
c.setdefault("storage", {})["files"] = [{"path": "/etc/ssh/sshd_config.d/01-build.conf", "mode": 384,
    "contents": {"source": "data:,PasswordAuthentication%20yes%0A"}}]
json.dump(c, open(sys.argv[2], "w"))
PY
echo 'instance-id: build' > "$BUILD/seed/meta-data"
cat > "$BUILD/vars.json" <<EOT
{
  "accelerator": "kvm", "cpus": "4", "memory": "4096", "disk_size": "20480",
  "disk_image": "true", "iso_url": "$img", "iso_checksum_type": "sha256",
  "iso_checksum": "$(sha256sum "$img" | cut -d' ' -f1)",
  "boot_command_prefix": "", "boot_media_path": "", "boot_command_suffix": "", "boot_wait": "20s",
  "cd_files": "$BUILD/seed/*", "ssh_password": "$PASSWORD", "oem_id": "",
  "kubernetes_semver": "$KUBERNETES_VERSION", "kubernetes_series": "$series",
  "output_directory": "$BUILD/out"
}
EOT
export PACKER_LOG=0 ANSIBLE_NOCOLOR=1 PACKER_NO_COLOR=1
if ! PACKER_VAR_FILES="$BUILD/vars.json" make build-qemu-flatcar > "$BUILD/build.log" 2>&1; then
  # Only what the build itself said, without Packer's own crash dump.
  sed -e 's/\x1b\[[0-9;]*m//g' "$BUILD/build.log" | grep -vE 'packer-plugin|plugin process exited|machine readable' |
    grep -E 'PLAY|TASK|fatal|UNREACHABLE|FAILED|unreachable=|msg|rror|qemu: (Provision|Connected|Waiting|Post-reboot|Build)|sshd|\+ ' | cut -c1-900 | tail -45
  exit 1
fi
tail -5 "$BUILD/build.log"
disk="$(ls "$BUILD"/out/* | head -1)"

echo "== what the build left for the first boot"
sudo modprobe nbd max_part=16
sudo qemu-nbd -c /dev/nbd0 "$disk"; sleep 3; sudo partprobe /dev/nbd0 || true; sleep 2
sudo lsblk -o NAME,SIZE,LABEL,PARTLABEL /dev/nbd0
mkdir -p "$BUILD/m"
esp="$(sudo blkid -t LABEL=EFI-SYSTEM -o device /dev/nbd0p*)"; root="$(sudo blkid -t LABEL=ROOT -o device /dev/nbd0p*)"; oem="$(sudo blkid -t LABEL=OEM -o device /dev/nbd0p*)"
sudo mount "$esp" "$BUILD/m"; sudo ls -la "$BUILD/m/flatcar"
if sudo test -e "$BUILD/m/flatcar/first_boot"; then echo "first_boot: present"; else echo "first_boot: missing, adding it"; sudo touch "$BUILD/m/flatcar/first_boot"; fi
sudo umount "$BUILD/m"
sudo mount "$root" "$BUILD/m"; sudo ls -la "$BUILD/m/etc/machine-id" || true
sudo rm -f "$BUILD/m/etc/machine-id" "$BUILD/m/etc/ssh/sshd_config.d/01-build.conf"
sudo ls "$BUILD/m/opt/bin" | tr '\n' ' '; echo; sudo umount "$BUILD/m"
sudo mount -o ro "$oem" "$BUILD/m"; sudo ls -la "$BUILD/m"; sudo cat "$BUILD/m/grub.cfg" "$BUILD/m/oem-release" 2>/dev/null; sudo umount "$BUILD/m"
sudo qemu-nbd -d /dev/nbd0
qemu-img convert -c -O qcow2 "$disk" "$OUT"
ls -lh "$OUT"
