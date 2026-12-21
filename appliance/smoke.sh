#!/usr/bin/env bash
# Boots a built appliance in QEMU the way Proxmox runs it (VirtIO SCSI, an
# empty data disk, a cloud-init drive with a static address and an SSH key)
# and checks it; then replaces the OS disk with a fresh copy of the image,
# keeps the data disk, and checks that the management cluster, the SSH host
# keys and the appliance state survived (S10 test T6). Usage:
#
#   appliance/smoke.sh IMAGE.qcow2 WORK-DIR
#
# Needs KVM, qemu-system-x86, qemu-utils, cloud-image-utils, openssh-client,
# and Go (to install age-keygen for the backup check).
set -euo pipefail

IMAGE="$(realpath "${1:?usage: smoke.sh IMAGE.qcow2 WORK-DIR}")"
WORK="${2:?usage: smoke.sh IMAGE.qcow2 WORK-DIR}"
mkdir -p "$WORK"
WORK="$(cd "$WORK" && pwd)"
PORT="${SSH_PORT:-2222}"

step() { printf '\n==> %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

ssh-keygen -q -t ed25519 -N '' -f "$WORK/id" <<<y >/dev/null
: >"$WORK/known_hosts"
cat >"$WORK/user-data" <<EOF
#cloud-config
ssh_authorized_keys:
  - $(cat "$WORK/id.pub")
EOF
printf 'instance-id: kurnik-smoke\nlocal-hostname: kurnik-appliance\n' >"$WORK/meta-data"
# A static address, as a Proxmox cloud-init drive gives it (QEMU's user
# network: 10.0.2.0/24, gateway .2, DNS .3).
cat >"$WORK/network-config" <<'EOF'
version: 2
ethernets:
  nic0:
    match: {name: "e*"}
    addresses: [10.0.2.15/24]
    routes: [{to: default, via: 10.0.2.2}]
    nameservers: {addresses: [10.0.2.3]}
EOF
cloud-localds -N "$WORK/network-config" "$WORK/seed.iso" "$WORK/user-data" "$WORK/meta-data"
qemu-img create -q -f qcow2 "$WORK/data.qcow2" 40G

vm() { ssh -i "$WORK/id" -p "$PORT" -o UserKnownHostsFile="$WORK/known_hosts" \
  -o StrictHostKeyChecking="${STRICT:-accept-new}" -o ConnectTimeout=5 -o BatchMode=yes kurnik@127.0.0.1 "$@"; }

# boot OS-DISK SERIAL-LOG: starts the VM in the background. NO_SEED=1 starts
# it without the cloud-init drive.
boot() {
  local seed=(-drive "file=$WORK/seed.iso,media=cdrom,readonly=on")
  [ -z "${NO_SEED:-}" ] || seed=()
  qemu-img create -q -f qcow2 -b "$IMAGE" -F qcow2 "$1"
  qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m 6144 \
    -display none -serial "file:$2" -monitor none -daemonize -pidfile "$WORK/qemu.pid" \
    -device virtio-scsi-pci,id=scsi \
    -drive if=none,id=os,file="$1",format=qcow2 -device scsi-hd,drive=os,bootindex=0 \
    -drive if=none,id=data,file="$WORK/data.qcow2",format=qcow2 -device scsi-hd,drive=data \
    "${seed[@]}" \
    -nic user,model=virtio-net-pci,net=10.0.2.0/24,hostfwd=tcp:127.0.0.1:"$PORT"-:22
  local start=$SECONDS
  until vm true 2>/dev/null; do
    ((SECONDS - start < 300)) || { tail -n 60 "$2"; fail "no SSH after 300 s"; }
    sleep 3
  done
  echo "SSH answers $((SECONDS - start)) s after start"
  # Boot finishes when the appliance's units have run.
  vm sudo systemctl is-system-running --wait >/dev/null || vm sudo systemctl --failed --no-pager
}

shutdown_vm() {
  vm sudo systemctl poweroff || true
  local pid start=$SECONDS
  pid=$(cat "$WORK/qemu.pid")
  while kill -0 "$pid" 2>/dev/null; do
    ((SECONDS - start < 180)) || fail "the VM did not power off in 180 s"
    sleep 2
  done
}

step "First boot: empty data disk"
boot "$WORK/os1.qcow2" "$WORK/serial1.log"
for u in disk images kind network banner; do
  vm systemctl is-active --quiet "kurnik-appliance-$u" || { vm sudo journalctl -u "kurnik-appliance-$u" --no-pager; fail "kurnik-appliance-$u is not active"; }
done
for m in /var/lib/docker /var/lib/containerd /var/lib/kurnik-appliance /root/.kube; do
  grep -q '\[/' <<<"$(vm sudo findmnt -no SOURCE "$m")" || fail "$m is not a bind mount from the data disk"
done
[ "$(vm cat /run/kurnik-appliance/disk)" = formatted ] || fail "the data disk was not formatted on first boot"
vm 'docker --version; sudo docker info -f "{{.Driver}}"'
eval "$(vm cat /etc/kurnik/appliance.env | grep -E '^[A-Z_]+=')"
for img in "$KURNIK_OPERATOR_IMAGE" "$KURNIK_CAPMOX_IMAGE" "$KIND_NODE_IMAGE"; do
  vm sudo docker image inspect "$img" >/dev/null || fail "image $img was not loaded"
done
[ "$(vm kurnik version)" = "kurnik $KURNIK_VERSION" ] || fail "kurnik version is not $KURNIK_VERSION"
vm kind version; vm kubectl version --client; vm clusterctl version
vm cat /etc/issue.d/10-kurnik-address.issue
vm grep -q 'Address: 10.0.2.15' /etc/issue.d/10-kurnik-address.issue || fail "the banner does not show the address"
grep -q 'Address: 10.0.2.15' "$WORK/serial1.log" || fail "the serial console did not show the banner"
echo "setup wizard unit: $(vm systemctl is-enabled kurnik-setup.service || true)"
vm systemctl is-enabled --quiet unattended-upgrades || fail "unattended upgrades are off"
host_key="$(ssh-keygen -lf "$WORK/known_hosts" | awk '{print $2}' | sort -u)"

step "Management cluster in kind, as kurnik init creates it"
vm "printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n- role: control-plane\n  extraPortMappings:\n  - containerPort: 30443\n    hostPort: 30443\n    listenAddress: 0.0.0.0\n    protocol: TCP\n' >/tmp/kind.yaml"
start=$SECONDS
vm sudo -H kind create cluster --name kurnik --image "$KIND_NODE_IMAGE" --config /tmp/kind.yaml --wait 5m
echo "kind create took $((SECONDS - start)) s"
vm sudo -H kubectl create configmap keep -n default --from-literal=at=before-swap

step "Network set on the console, as without a cloud-init drive"
# The same address as now, so that SSH stays up; the SSH key goes with it.
vm sudo kurnik-appliance-network --address 10.0.2.15/24 --gateway 10.0.2.2 --dns 10.0.2.3 \
  --ssh-key "'$(cat "$WORK/id.pub")'" --yes || true
sleep 5
vm sudo netplan get ethernets.kurnik0
vm sudo test -f /var/lib/kurnik-data/network/60-kurnik-appliance.yaml || fail "network settings not saved on the data disk"
vm test ! -e /etc/netplan/50-cloud-init.yaml || fail "cloud-init's network file is still there"

step "Shut down, replace the OS disk, keep the data disk, no cloud-init drive"
shutdown_vm
rm "$WORK/os1.qcow2"
# No cloud-init drive: address and SSH key come only from the data disk.
NO_SEED=1 STRICT=yes boot "$WORK/os2.qcow2" "$WORK/serial2.log"
export STRICT=yes
# SSH answered with the key from the data disk; the netplan file is back.
vm sudo test -f /etc/netplan/60-kurnik-appliance.yaml || fail "the network settings were not restored from the data disk"
echo "SSH host key kept: $host_key"
[ "$(vm cat /run/kurnik-appliance/disk)" = kept ] || fail "the data disk was not kept"
vm sudo cat /var/lib/kurnik-appliance/appliance.log
grep -q 'node stopped cleanly' <<<"$(vm sudo cat /var/lib/kurnik-appliance/appliance.log)" ||
  fail "the kind node was not stopped cleanly at shutdown"
start=$SECONDS
until grep -q ' Ready' <<<"$(vm sudo -H kubectl get nodes --no-headers 2>/dev/null)"; do
  ((SECONDS - start < 300)) || { vm sudo -H kubectl get nodes || true; fail "the kind node is not Ready 300 s after boot"; }
  sleep 5
done
echo "kind node Ready $((SECONDS - start)) s after SSH answered"
[ "$(vm sudo -H kubectl get configmap keep -n default -o 'jsonpath={.data.at}')" = before-swap ] ||
  fail "the cluster's objects did not survive"

step "Hourly backup (issue #145): idle without its configuration, then one run"
vm systemctl is-enabled --quiet kurnik-backup.timer || fail "the backup timer is not enabled"
vm sudo systemctl start kurnik-backup.service
[ "$(vm systemctl show -P ConditionResult kurnik-backup.service)" = no ] ||
  fail "the backup ran without its configuration"
GOBIN="$WORK" go install filippo.io/age/cmd/age-keygen@v1.4.0
"$WORK/age-keygen" -pq -o "$WORK/backup.key" 2>/dev/null
vm sudo mkdir -p -m 0700 /var/lib/kurnik-appliance/backup
"$WORK/age-keygen" -y "$WORK/backup.key" | vm sudo tee /var/lib/kurnik-appliance/backup/recipients.txt >/dev/null
printf '%s\n' '{"to": "/mnt/kurnik-smoke-share", "keep": 2,' \
  '"recipientsFile": "/var/lib/kurnik-appliance/backup/recipients.txt"}' |
  vm sudo tee /var/lib/kurnik-appliance/backup/config.json >/dev/null
# The share is not mounted yet: an empty folder on the appliance's own disk
# must be refused (issue #154), not written to.
vm sudo mkdir -p /mnt/kurnik-smoke-share /var/tmp/kurnik-smoke-backups
! vm sudo systemctl start kurnik-backup.service || fail "the backup wrote to the appliance's own disk"
grep -q 'not on a network share' <<<"$(vm sudo journalctl -u kurnik-backup.service --no-pager)" ||
  fail "the refused backup did not say why"
# A FUSE mount stands in for the network share (kurnik counts FUSE as one:
# it carries sshfs and S3 mounts).
vm "sudo apt-get -o DPkg::Lock::Timeout=300 update -q >/dev/null && sudo apt-get install -yq bindfs >/dev/null
  sudo bindfs /var/tmp/kurnik-smoke-backups /mnt/kurnik-smoke-share" || fail "no FUSE share for the backup"
vm sudo systemctl start kurnik-backup.service ||
  { vm sudo journalctl -u kurnik-backup.service --no-pager | tail -50; fail "the backup service failed"; }
vm sudo ls -l /var/tmp/kurnik-smoke-backups
[ "$(vm sudo ls /var/tmp/kurnik-smoke-backups | grep -c '^kurnik-backup-.*\.tar\.gz\.age$')" = 1 ] ||
  fail "the backup service wrote no archive"
vm sudo umount /mnt/kurnik-smoke-share
shutdown_vm
printf '\nAppliance smoke test passed.\n'
