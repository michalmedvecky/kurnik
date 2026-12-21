#!/usr/bin/env bash
# S7, first stage: the Flatcar image on Proxmox by itself, with Ignition from
# a cloud-init drive as CAPMOX attaches one.
set -uo pipefail
. "$(dirname "$0")/lib.sh"
note "image: $(pve qm config 7001 | tr '\n' ' ')"
pve 'cat > /var/lib/vz/snippets/s7.ign <<EOT
{"ignition":{"version":"3.4.0"},"storage":{"files":[{"path":"/etc/s7","mode":420,"contents":{"source":"data:,hello"}}]}}
EOT
qm clone 7001 7050 --name s7
qm set 7050 --memory 3072 --cores 2 --ide2 ci-thin:cloudinit --citype nocloud --cicustom user=local:snippets/s7.ign --serial0 socket' 
pve 'qm start 7050'
ga() { pve "qm guest exec 7050 --timeout 30 -- $*" | python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(d.get("out-data",""), d.get("err-data",""), "exit", d.get("exitcode"))'; }
until_ok 300 "guest agent answers" pve qm agent 7050 ping || { pve 'timeout 5 socat - UNIX-CONNECT:/var/run/qemu-server/7050.serial0 | tail -30'; exit 1; }
show ga cat /etc/s7
show ga cat /etc/os-release
show ga systemctl is-system-running
show ga systemctl --failed --no-legend
show ga ls /opt/bin
show ga systemctl status containerd --no-pager
show ga which iscsiadm mount.nfs
show ga systemctl list-unit-files iscsid.service iscsi.service iscsid.socket qemu-guest-agent.service sshd.socket kubelet.service
show ga grep -c . /home/core/.ssh/authorized_keys
show ga passwd -S core
note done
