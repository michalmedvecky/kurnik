#!/usr/bin/env bash
# Starts a disposable single-node Proxmox VE 9 in a KVM virtual machine on
# this (Linux, KVM-capable) machine and prepares it for kurnik:
#
#   - network: bridge kurnikbr0 192.0.2.1/24 on this machine, Proxmox at
#     192.0.2.10, tenant subnets routed through it, NAT to the internet;
#   - storage: thin LVM pool "ci-thin" on a second disk; "local" takes imports;
#   - SDN zone "kurnik" (Simple), datacenter firewall on (input policy ACCEPT);
#   - API token kurnik@pve!ci with Administrator on /.
#
# It writes into $WORK: environment.yaml (ProxmoxEnvironment "ci"), token
# (user@realm!name=secret), id_ed25519 (root SSH key) and the VM's console log.
# Needs root (sudo), qemu-system-x86_64, qemu-img, cloud-localds, curl, ssh.
# It is meant for throwaway CI machines: it changes this machine's network.
set -euo pipefail

WORK="${WORK:-/mnt/kurnik-ci}"
PVE_MEMORY_MIB="${PVE_MEMORY_MIB:-5120}"
PVE_CPUS="${PVE_CPUS:-2}"
PVE_DATA_GIB="${PVE_DATA_GIB:-200}"
TENANT_SUBNETS="${TENANT_SUBNETS:-198.51.100.0/24 203.0.113.0/24}"
DEBIAN_IMAGE="${DEBIAN_IMAGE:-https://cloud.debian.org/images/cloud/trixie/latest/debian-13-generic-amd64.qcow2}"

BRIDGE=kurnikbr0
HOST_IP=192.0.2.1
PVE_IP=192.0.2.10
MAC=52:54:00:00:02:0a

step() { printf '\n==> %s\n' "$*"; }
pve() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ServerAliveInterval=30 \
  -o ConnectTimeout=5 -i "$WORK/id_ed25519" "root@$PVE_IP" "$@"; }
wait_ssh() {
  for _ in $(seq 60); do pve true 2>/dev/null && return 0; sleep 5; done
  echo "Proxmox VM does not answer SSH; neighbours, then the console:" >&2
  ip neigh show dev "$BRIDGE" >&2; ip -br link >&2
  pgrep -a qemu-system >&2 || echo "qemu is not running" >&2
  for cmd in "info status" "info block" "info network"; do
    echo "$cmd" | sudo python3 -I -c '
import socket, sys, time
s = socket.socket(socket.AF_UNIX); s.connect(sys.argv[1]); time.sleep(0.5); s.recv(65536)
s.sendall(sys.stdin.read().encode() + b"\n"); time.sleep(1); print(s.recv(65536).decode(errors="replace"))' \
      "$WORK/monitor.sock" >&2 || true
  done
  echo "console ($(sudo stat -c %s "$WORK/console.log") bytes), network lines, then its end:" >&2
  sudo grep -aE "netinfo|network|ifup|vmbr0|eth0|ens[0-9]|enp[0-9]|FAILED" "$WORK/console.log" | tail -40 >&2
  sudo tail -15 "$WORK/console.log" >&2; return 1
}

mkdir -p "$WORK"
cd "$WORK"

step "network on this machine"
uplink="$(ip -4 route show default | awk '{print $5; exit}')"
sudo ip link add "$BRIDGE" type bridge 2>/dev/null || true
sudo ip addr replace "$HOST_IP/24" dev "$BRIDGE"
sudo ip link set "$BRIDGE" up
sudo ip tuntap add tap-pve mode tap 2>/dev/null || true
sudo ip link set tap-pve master "$BRIDGE" up
sudo sysctl -qw net.ipv4.ip_forward=1
sudo iptables -t nat -C POSTROUTING -s 192.0.2.0/24 -o "$uplink" -j MASQUERADE 2>/dev/null ||
  sudo iptables -t nat -A POSTROUTING -s 192.0.2.0/24 -o "$uplink" -j MASQUERADE
# Docker drops forwarded traffic it does not know; let the bridge through.
for chain in DOCKER-USER FORWARD; do
  if sudo iptables -L "$chain" -n >/dev/null 2>&1; then
    sudo iptables -I "$chain" -i "$BRIDGE" -j ACCEPT
    sudo iptables -I "$chain" -o "$BRIDGE" -j ACCEPT
  fi
done
for net in $TENANT_SUBNETS; do sudo ip route replace "$net" via "$PVE_IP"; done

step "Debian 13 virtual machine"
[ -f id_ed25519 ] || ssh-keygen -q -t ed25519 -N '' -f id_ed25519
curl -fsSLo debian.qcow2 "$DEBIAN_IMAGE"
qemu-img create -q -f qcow2 -F qcow2 -b debian.qcow2 root.qcow2 32G
qemu-img create -q -f qcow2 data.qcow2 "${PVE_DATA_GIB}G"
cat > user-data <<EOF
#cloud-config
hostname: pve
fqdn: pve.ci.invalid
manage_etc_hosts: false
disable_root: false
ssh_pwauth: false
ssh_authorized_keys: ["$(cat id_ed25519.pub)"]
bootcmd:
  - [sh, -c, 'printf "127.0.0.1 localhost\n$PVE_IP pve.ci.invalid pve\n" > /etc/hosts']
EOF
cat > network-config <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "$MAC"}
    set-name: eth0
    addresses: [$PVE_IP/24]
    routes: [{to: default, via: $HOST_IP}]
    nameservers: {addresses: [1.1.1.1, 9.9.9.9]}
EOF
cloud-localds -N network-config seed.iso user-data
start_vm() {
  sudo qemu-system-x86_64 -name pve -accel kvm -cpu host -smp "$PVE_CPUS" -m "$PVE_MEMORY_MIB" \
    -drive file=root.qcow2,if=none,id=root,cache=unsafe,discard=unmap \
    -device virtio-blk-pci,drive=root,bootindex=0 \
    -drive file=data.qcow2,if=none,id=data,cache=unsafe,discard=unmap \
    -device virtio-blk-pci,drive=data,serial=data \
    -drive file=seed.iso,if=none,id=seed,media=cdrom,readonly=on \
    -device ide-cd,drive=seed \
    -monitor "unix:$WORK/monitor.sock,server,nowait" \
    -netdev tap,id=n0,ifname=tap-pve,script=no,downscript=no \
    -device virtio-net-pci,netdev=n0,mac="$MAC" \
    -display none -serial "file:$WORK/console.log" -daemonize -pidfile "$WORK/qemu.pid"
}
start_vm
wait_ssh
pve 'test -e /dev/kvm' || { echo "no /dev/kvm in the Proxmox VM: nested virtualization is off" >&2; exit 1; }

step "Proxmox VE 9"
pve 'set -eu
  export DEBIAN_FRONTEND=noninteractive
  curl -fsSLo /usr/share/keyrings/proxmox-archive-keyring.gpg \
    https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
  cat > /etc/apt/sources.list.d/pve.sources <<EOT
Types: deb
URIs: http://download.proxmox.com/debian/pve
Suites: trixie
Components: pve-no-subscription
Signed-By: /usr/share/keyrings/proxmox-archive-keyring.gpg
EOT
  apt-get update -q
  echo "postfix postfix/main_mailer_type select No configuration" | debconf-set-selections
  # The image names its boot disk by an ID this VM does not have.
  echo "grub-pc grub-pc/install_devices multiselect /dev/vda" | debconf-set-selections
  if ! apt-get install -yq proxmox-ve postfix open-iscsi chrony >/var/log/pve-install.log 2>&1; then
    tail -20 /var/log/pve-install.log; exit 1
  fi
  rm -f /etc/apt/sources.list.d/pve-enterprise.sources /etc/apt/sources.list.d/ceph.sources
  # Hand the network to ifupdown2, as on an installed Proxmox node.
  rm -f /etc/netplan/*.yaml /etc/network/interfaces.d/50-cloud-init*
  echo "network: {config: disabled}" > /etc/cloud/cloud.cfg.d/99-no-network.cfg
  systemctl disable systemd-networkd.service systemd-networkd.socket 2>/dev/null || true
  # netplan named the interface eth0; without it, udev gives it its path name.
  ids=$(udevadm test-builtin net_id /sys/class/net/eth0 2>/dev/null)
  nic=$(for k in ONBOARD SLOT PATH; do echo "$ids" | sed -n "s/^ID_NET_NAME_$k=//p"; done | head -1)
  echo "network device: ${nic:?no path name for eth0}"
  # Shows the network on the serial console at boot, for when SSH does not answer.
  cat > /etc/systemd/system/kurnik-netinfo.service <<EOT
[Unit]
After=network-online.target
[Service]
Type=oneshot
ExecStart=/bin/sh -c "(ip -br link; ip -br addr; ip route; systemctl --failed --no-legend) | sed s/^/netinfo:/ >/dev/ttyS0"
[Install]
WantedBy=multi-user.target
EOT
  systemctl enable kurnik-netinfo.service
  cat > /etc/network/interfaces <<EOT
auto lo
iface lo inet loopback

iface $nic inet manual

auto vmbr0
iface vmbr0 inet static
	address '"$PVE_IP"'/24
	gateway '"$HOST_IP"'
	bridge-ports $nic
	bridge-stp off
	bridge-fd 0

source /etc/network/interfaces.d/*
EOT
  printf "nameserver 1.1.1.1\nnameserver 9.9.9.9\n" > /etc/resolv.conf.kurnik
  echo "net.ipv4.ip_forward = 1" > /etc/sysctl.d/90-kurnik.conf
  pveversion'

step "reboot into the Proxmox kernel"
pve 'systemctl reboot' || true
sleep 10
wait_ssh
pve 'set -eu
  rm -f /etc/resolv.conf && cp /etc/resolv.conf.kurnik /etc/resolv.conf
  pveversion; uname -r; test -e /dev/kvm'

step "storage, SDN zone, firewall, API token"
pve 'set -eu
  disk=/dev/disk/by-id/virtio-data
  pvcreate -q "$disk"
  vgcreate -q ci "$disk"
  lvcreate -q -l 95%FREE --thinpool data ci
  pvesm add lvmthin ci-thin --vgname ci --thinpool data --content images,rootdir
  pvesm set local --content iso,vztmpl,backup,snippets,import
  pvesh create /cluster/sdn/zones --zone kurnik --type simple --ipam pve
  pvesh set /cluster/sdn
  pvesh set /cluster/firewall/options --enable 1 --policy_in ACCEPT --policy_out ACCEPT
  pveum user add kurnik@pve --comment "kurnik CI"
  pveum acl modify / --users kurnik@pve --roles Administrator' >&2
pve 'pveum user token add kurnik@pve ci --privsep 0 --output-format json' > token.json
python3 -I -c 'import json,sys; t=json.load(open(sys.argv[1])); print(t["full-tokenid"]+"="+t["value"])' \
  token.json > token
rm token.json
chmod 600 token

cat > environment.yaml <<EOF
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: ci
spec:
  endpoint:
    urls: [https://$PVE_IP:8006]
    insecureSkipVerify: true
  nodes: [pve]
  templatePool: kurnik-images
  storage: [ci-thin]
  network:
    zone: kurnik
    dnsServers: [1.1.1.1]
  vmidRange: { start: 7100, end: 7999 }
EOF

curl -fsSk "https://$PVE_IP:8006/api2/json/version" -H "Authorization: PVEAPIToken=$(cat token)" >/dev/null
step "Proxmox VE is ready at https://$PVE_IP:8006"
