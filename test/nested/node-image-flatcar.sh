#!/usr/bin/env bash
# Builds the Flatcar node image (decision 0036) and writes it compressed to
# $1 (qcow2). image-builder's own Flatcar target installs from the ISO; this
# starts from Flatcar's Proxmox VE image instead, whose OEM part brings the
# guest agent. Needs KVM, qemu, xorriso, python3-venv, git, make, openssl,
# and root for the last step (it mounts the image).
set -euo pipefail

OUT="${1:?usage: node-image-flatcar.sh OUTPUT.qcow2}"
IMAGE_BUILDER_REF="${IMAGE_BUILDER_REF:-v0.1.55}"
KUBERNETES_VERSION="${KUBERNETES_VERSION:-v1.36.7}"
export FLATCAR_VERSION="${FLATCAR_VERSION:-4757.2.6}" FLATCAR_CHANNEL=stable
# SHA-256 of the downloaded image; set it along with another FLATCAR_VERSION.
FLATCAR_SHA256="${FLATCAR_SHA256:-37088e2dcf24d32043cc58673bb28c73e8b0ca214aba06b14ea339a15d306225}"
BUILD="${BUILD:-/mnt/kurnik-image}"

mkdir -p "$BUILD/seed"
base="$BUILD/flatcar.img"
file=flatcar_production_proxmoxve_image.img
curl -fsSL -o "$base" "https://stable.release.flatcar-linux.net/amd64-usr/$FLATCAR_VERSION/$file"
sum="$(sha256sum "$base" | cut -d' ' -f1)"
echo "Flatcar $FLATCAR_VERSION, $file: sha256 $sum"
if [ -n "$FLATCAR_SHA256" ] && [ "$sum" != "$FLATCAR_SHA256" ]; then
  echo "expected sha256 $FLATCAR_SHA256" >&2
  exit 1
fi

git clone -q --depth 1 --branch "$IMAGE_BUILDER_REF" https://github.com/kubernetes-sigs/image-builder "$BUILD/image-builder"
cd "$BUILD/image-builder/images/capi"
# image-builder pulls kubeadm's images with a v1beta3 configuration, which
# kubeadm 1.37 no longer reads. Its main branch has v1beta4, for 1.31 and later.
config=ansible/roles/kubernetes/templates/etc/kubeadm.yml
sed -i 's|kubeadm.k8s.io/v1beta3|kubeadm.k8s.io/v1beta4|' "$config"
grep -q 'kubeadm.k8s.io/v1beta4' "$config"
# Flatcar's Proxmox VE image runs afterburn, which leaves the cloud-init
# drive mounted under /tmp; image-builder's cleanup of /tmp then fails (busy).
python3 - <<'PY'
p = "ansible/roles/sysprep/tasks/main.yml"
s = open(p).read()
anchor = "- name: Find temp files\n"
assert s.count(anchor) == 1, "image-builder changed: look at the /tmp cleanup again"
open(p, "w").write(s.replace(anchor, """- name: Unmount what afterburn left in /tmp
  ansible.builtin.shell: findmnt -rno TARGET | grep '^/tmp/afterburn' | xargs -r umount
  changed_when: true

""" + anchor))
PY
# image-builder needs a newer Ansible than the runner's: give it its own.
python3 -m venv "$BUILD/venv"
export PATH="$BUILD/venv/bin:$PWD/.local/bin:$HOME/.local/bin:$PATH"
pip install -q "ansible-core==$(sed -n 's/^_version_ansible_core="\(.*\)"$/\1/p' hack/utils.sh)"

# The build logs in with a password made for this run, which Ignition sets.
password="$(openssl rand -hex 12)"
python3 - "$(openssl passwd -6 "$password")" "$BUILD/seed/user-data" <<'PY'
import json, sys
c = json.load(open("packer/files/flatcar/ignition/bootstrap-pass-auth.json"))
c["passwd"]["users"][0]["passwordHash"] = sys.argv[1]
# Flatcar's sshd refuses passwords; removed from the image below.
c.setdefault("storage", {})["files"] = [{"path": "/etc/ssh/sshd_config.d/01-build.conf", "mode": 0o600,
    "contents": {"source": "data:,PasswordAuthentication%20yes%0A"}}]
json.dump(c, open(sys.argv[2], "w"))
PY
echo 'instance-id: build' > "$BUILD/seed/meta-data"
cat > "$BUILD/vars.json" <<EOF
{
  "accelerator": "kvm", "cpus": "4", "memory": "4096", "disk_size": "20480",
  "disk_image": "true", "iso_url": "$base", "iso_checksum_type": "sha256", "iso_checksum": "$sum",
  "boot_command_prefix": "", "boot_media_path": "", "boot_command_suffix": "", "boot_wait": "20s",
  "cd_files": "$BUILD/seed/*", "ssh_password": "$password", "oem_id": "",
  "ansible_extra_vars": "ansible_python_interpreter=/opt/bin/python flatcar_disable_autologin=true",
  "kubernetes_semver": "$KUBERNETES_VERSION", "kubernetes_series": "${KUBERNETES_VERSION%.*}",
  "output_directory": "$BUILD/out"
}
EOF
export PACKER_LOG=0 PACKER_NO_COLOR=1 ANSIBLE_NOCOLOR=1
PACKER_VAR_FILES="$BUILD/vars.json" make build-qemu-flatcar 2>&1 | tee "$BUILD/build.log"
disk="$(ls "$BUILD"/out/* | head -1)"

# A clone must run Ignition as on a first boot, get its own machine ID and
# know neither the build's user nor its SSH setting.
nbd="${NBD:-/dev/nbd0}" mnt="$BUILD/mnt"
sudo modprobe nbd max_part=16
sudo qemu-nbd -c "$nbd" "$disk"
trap 'sudo umount "$mnt" 2>/dev/null || true; sudo qemu-nbd -d "$nbd" >/dev/null' EXIT
sudo udevadm settle
sudo partprobe "$nbd"
sudo udevadm settle
part() { sudo blkid -t "LABEL=$1" -o device "$nbd"p*; }
mkdir -p "$mnt"
sudo mount "$(part EFI-SYSTEM)" "$mnt"
sudo touch "$mnt/flatcar/first_boot"
sudo umount "$mnt"
sudo mount "$(part ROOT)" "$mnt"
# The files ending in - are userdel's backups, which still have the user.
sudo rm -f "$mnt/etc/machine-id" "$mnt/etc/ssh/sshd_config.d/01-build.conf" \
  "$mnt"/etc/{passwd,shadow,group,gshadow}-
for f in passwd shadow; do
  if sudo grep '^builder:' "$mnt/etc/$f" 2>/dev/null | grep -q '\$6\$'; then
    echo "the build's user still has a password in the image" >&2
    exit 1
  fi
done
sudo test -x "$mnt/opt/bin/kubeadm"
sudo umount "$mnt"
sudo mount -o ro "$(part OEM)" "$mnt"
if sudo grep -q flatcar.autologin "$mnt/grub.cfg"; then
  echo "the image still logs in on the console by itself" >&2
  exit 1
fi
sudo umount "$mnt"
sudo qemu-nbd -d "$nbd" >/dev/null
trap - EXIT

qemu-img convert -c -p -O qcow2 "$disk" "$OUT"
ls -lh "$OUT"
