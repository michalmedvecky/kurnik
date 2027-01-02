#!/usr/bin/env bash
# Throwaway: boots the appliance N times, looks for a restart of containerd in
# the first minutes and prints who did it.
set -uo pipefail
IMAGE="$(realpath "$1")"; WORK="$2"; N="$3"; mkdir -p "$WORK"; WORK="$(cd "$WORK" && pwd)"
ssh-keygen -q -t ed25519 -N '' -f "$WORK/id"
printf '#cloud-config\nssh_authorized_keys:\n  - %s\n' "$(cat "$WORK/id.pub")" >"$WORK/user-data"
printf 'instance-id: spike\nlocal-hostname: kurnik-appliance\n' >"$WORK/meta-data"
cloud-localds "$WORK/seed.iso" "$WORK/user-data" "$WORK/meta-data"
vm() { ssh -q -i "$WORK/id" -p 2222 -o UserKnownHostsFile=/dev/null -o StrictHostKeyChecking=no -o ConnectTimeout=5 -o BatchMode=yes kurnik@127.0.0.1 "$@"; }
for n in $(seq "$N"); do
  rm -f "$WORK"/*.qcow2
  qemu-img create -q -f qcow2 "$WORK/data.qcow2" 40G
  qemu-img create -q -f qcow2 -b "$IMAGE" -F qcow2 "$WORK/os.qcow2"
  qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m 6144 -display none -serial null -monitor none -daemonize \
    -pidfile "$WORK/pid" -device virtio-scsi-pci,id=scsi \
    -drive if=none,id=os,file="$WORK/os.qcow2",format=qcow2 -device scsi-hd,drive=os,bootindex=0 \
    -drive if=none,id=data,file="$WORK/data.qcow2",format=qcow2 -device scsi-hd,drive=data \
    -drive "file=$WORK/seed.iso,media=cdrom,readonly=on" -nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:2222-:22
  for _ in $(seq 60); do vm true && break; sleep 3; done
  vm 'for i in $(seq 90); do systemctl show -P MainPID containerd; sleep 2; done | uniq | tr "\n" " "' >"$WORK/pids"
  echo "== boot $n: containerd pids $(cat "$WORK/pids")"
  vm 'systemctl show containerd docker -p Id -p NRestarts -p ExecMainStartTimestamp; systemd-analyze | head -1; journalctl -b -o short-precise -q -u containerd -u docker | grep -iE "systemd\[1\]|panic|fatal|signal" | cut -c1-200'
  if [ "$n" = 1 ] || [ "$(wc -w <"$WORK/pids")" -gt 1 ]; then
    vm 'systemctl list-timers --all --no-pager; ls -l --time-style=full-iso /var/lib/systemd/timers
      sudo journalctl -b -o short-precise -q | grep -iE "apt|unattended|needrestart|reload|reexec|oom|containerd.service|docker.service|snapd|packagekit|Stopping|Stopped" | cut -c1-220 | tail -120
      sudo cat /var/log/unattended-upgrades/*.log; sudo tail -40 /var/log/apt/history.log'
  fi
  kill "$(cat "$WORK/pid")"; sleep 3
done
