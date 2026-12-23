#!/usr/bin/env bash
# A fresh Ubuntu 24.04 VM at 192.0.2.10 as the management host.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); w=/mnt/vm; mkdir -p $w && cd $w
curl -fsSLO https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
curl -fsSL https://cloud-images.ubuntu.com/noble/current/SHA256SUMS | grep ' \*noble-server-cloudimg-amd64.img$' | sha256sum -c -
qemu-img create -q -f qcow2 -b noble-server-cloudimg-amd64.img -F qcow2 disk.qcow2 50G
ssh-keygen -q -t ed25519 -N '' -f key
printf '#cloud-config\nhostname: mgmt\nssh_authorized_keys: ["%s"]\n' "$(cat key.pub)" > user-data
printf 'instance-id: mgmt\n' > meta-data
xorriso -as mkisofs -quiet -V cidata -J -r -o seed.iso user-data meta-data 2>/dev/null
qemu-system-x86_64 -enable-kvm -cpu host -smp 4 -m 11G -display none -daemonize -serial file:$w/serial.log \
  -drive file=disk.qcow2,if=virtio,cache=unsafe -drive file=seed.iso,media=cdrom \
  -netdev user,id=n,net=192.0.2.0/24,host=192.0.2.2,dhcpstart=192.0.2.10,hostfwd=tcp:127.0.0.1:2222-:22 -device virtio-net-pci,netdev=n
o="-q -i $w/key -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -o ServerAliveInterval=15"
up() { for _ in $(seq 90); do ssh $o ubuntu@127.0.0.1 true 2>/dev/null && return; sleep 3; done; tail -30 $w/serial.log; return 1; }
up
scp ${o/-p 2222/-P 2222} "$here/host.sh" "$here/../../../docs/install.md" ubuntu@127.0.0.1:
ssh $o ubuntu@127.0.0.1 ip -br a
rc=0
ssh $o ubuntu@127.0.0.1 bash host.sh before || rc=1
ssh $o ubuntu@127.0.0.1 bash host.sh tools "${GITHUB_REPOSITORY:-michalmedvecky/kurnik}" "${GITHUB_SHA:-main}" || rc=1
b=$(ssh $o ubuntu@127.0.0.1 cat /proc/sys/kernel/random/boot_id)
ssh $o ubuntu@127.0.0.1 sudo systemctl reboot || true
for _ in $(seq 60); do n=$(ssh $o ubuntu@127.0.0.1 cat /proc/sys/kernel/random/boot_id 2>/dev/null || true); [ -n "$n" ] && [ "$n" != "$b" ] && break; sleep 3; done
up
n=$(ssh $o ubuntu@127.0.0.1 cat /proc/sys/kernel/random/boot_id)
if [ "$n" = "$b" ]; then echo "CHECK FAILED: the VM did not restart"; exit 1; fi
ssh $o ubuntu@127.0.0.1 bash host.sh after || rc=1
exit $rc
