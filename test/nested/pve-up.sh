#!/usr/bin/env bash
# Starts a disposable single-node Proxmox VE 9 in a privileged systemd
# container on this (Linux, KVM-capable) machine and prepares it for kurnik.
# A container, not a VM: the cluster nodes then run one level of nesting
# lower, which makes them boot several times faster on a CI runner.
#
#   - network: bridge kurnikbr0 192.0.2.1/24 on this machine, Proxmox at
#     192.0.2.10, tenant subnets routed through it, NAT to the internet;
#   - storage: thin LVM pool "ci-thin" on a loop device; "local" takes imports;
#   - SDN zone "kurnik" (Simple), datacenter firewall on (input policy ACCEPT);
#   - API token kurnik@pve!ci with Administrator on /.
#
# It writes into $WORK: environment.yaml (ProxmoxEnvironment "ci", with the
# CA of Proxmox's certificate, also in pve-root-ca.pem), token
# (user@realm!name=secret) and id_ed25519 (root SSH key into the container).
# Needs root (sudo), docker, curl, ssh, losetup, lvm2. It is meant for throwaway CI
# machines and runs once per machine: it changes this machine's network and
# kernel settings.
set -euo pipefail
trap 'echo "pve-up.sh: line $LINENO failed: $BASH_COMMAND" >&2' ERR

WORK="${WORK:-/mnt/kurnik-ci}"
PVE_DATA_GIB="${PVE_DATA_GIB:-200}"
TENANT_SUBNETS="${TENANT_SUBNETS:-198.51.100.0/24 203.0.113.0/24}"

BRIDGE=kurnikbr0
HOST_IP=192.0.2.1
PVE_IP=192.0.2.10

step() { printf '\n==> %s\n' "$*"; }
pve() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ServerAliveInterval=30 \
  -o ConnectTimeout=5 -i "$WORK/id_ed25519" "root@$PVE_IP" "$@"; }

mkdir -p "$WORK/vz"
cd "$WORK"

step "kernel modules and network on this machine"
# The container shares this machine's kernel: load what Proxmox's firewall,
# SDN and VMs need here.
for m in br_netfilter ip_set ip_set_hash_net ip_set_hash_ip tun vhost_net dm_mod dm_snapshot dm_thin_pool loop; do
  sudo modprobe "$m"
done
uplink="$(ip -4 route show default | awk '{print $5; exit}')"
sudo ip link add "$BRIDGE" type bridge 2>/dev/null || true
sudo ip addr replace "$HOST_IP/24" dev "$BRIDGE"
sudo ip link set "$BRIDGE" up
sudo sysctl -qw net.ipv4.ip_forward=1
# Tenant VMs reach the internet (images, packages) through this machine.
for net in 192.0.2.0/24 $TENANT_SUBNETS; do
  sudo iptables -t nat -C POSTROUTING -s "$net" -o "$uplink" -j MASQUERADE 2>/dev/null ||
    sudo iptables -t nat -A POSTROUTING -s "$net" -o "$uplink" -j MASQUERADE
done
# Docker drops forwarded traffic it does not know; let the bridge through.
for chain in DOCKER-USER FORWARD; do
  if sudo iptables -L "$chain" -n >/dev/null 2>&1; then
    sudo iptables -I "$chain" -i "$BRIDGE" -j ACCEPT
    sudo iptables -I "$chain" -o "$BRIDGE" -j ACCEPT
  fi
done

step "Debian 13 container with systemd"
[ -f id_ed25519 ] || ssh-keygen -q -t ed25519 -N '' -f id_ed25519
mkdir -p image
cp id_ed25519.pub image/authorized_keys
cat > image/Dockerfile <<'EOT'
# trixie on 2026-12-21; Proxmox's packages come from its own repository.
FROM debian:trixie@sha256:db311a288aef4e4e0a3c2c1de9a948150774c7a16ac449fc117c899faff8902c
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -yq --no-install-recommends \
      systemd systemd-sysv dbus curl ca-certificates iproute2 iptables kmod openssh-server equivs \
    && rm -rf /var/lib/apt/lists/*
COPY authorized_keys /root/.ssh/authorized_keys
# Modules are loaded on the host; the container cannot and need not.
RUN systemctl mask systemd-modules-load.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
EOT
docker build -q -t kurnik-pve image >/dev/null
# The host's /dev: the loop device and LVM's device nodes live there.
docker run -d --name pve --hostname pve --privileged --cgroupns=host --network none \
  --add-host "pve.ci.invalid pve:$PVE_IP" \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw -v /lib/modules:/lib/modules:ro -v /dev:/dev \
  --tmpfs /run --tmpfs /run/lock -v "$WORK/vz:/var/lib/vz" kurnik-pve >/dev/null
pid="$(docker inspect -f '{{.State.Pid}}' pve)"
sudo ip link add veth-pve type veth peer name eth0 netns "$pid"
sudo ip link set veth-pve master "$BRIDGE" up
sudo nsenter -t "$pid" -n sh -c "ip addr add $PVE_IP/24 dev eth0 && ip link set eth0 up &&
  ip route add default via $HOST_IP && sysctl -qw net.ipv4.ip_forward=1"
for net in $TENANT_SUBNETS; do sudo ip route replace "$net" via "$PVE_IP"; done
docker exec pve sh -c 'printf "nameserver 1.1.1.1\nnameserver 9.9.9.9\n" > /etc/resolv.conf'
for _ in $(seq 30); do pve true 2>/dev/null && break; sleep 2; done
pve true

step "Proxmox VE 9"
pve 'set -eu
  export DEBIAN_FRONTEND=noninteractive
  curl -fsSLo /usr/share/keyrings/proxmox-archive-keyring.gpg \
    https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
  # The hash in Proxmox'"'"'s administration guide, "Secure Apt".
  echo "136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45  /usr/share/keyrings/proxmox-archive-keyring.gpg" |
    sha256sum -c --quiet -
  cat > /etc/apt/sources.list.d/pve.sources <<EOT
Types: deb
URIs: http://download.proxmox.com/debian/pve
Suites: trixie
Components: pve-no-subscription
Signed-By: /usr/share/keyrings/proxmox-archive-keyring.gpg
EOT
  mkdir -p /etc/network
  printf "auto lo\niface lo inet loopback\n\nsource /etc/network/interfaces.d/sdn\n" > /etc/network/interfaces
  # The container runs this machine'"'"'s kernel: stand in for Proxmox'"'"'s.
  cd /tmp && printf "Package: proxmox-default-kernel\nVersion: 99\nArchitecture: all\nDescription: none, the host kernel\n" > k.ctl
  equivs-build k.ctl >/dev/null && dpkg -i proxmox-default-kernel_99_all.deb >/dev/null
  apt-get update -q
  echo "postfix postfix/main_mailer_type select No configuration" | debconf-set-selections
  if ! apt-get install -yq --no-install-recommends pve-manager qemu-server pve-firewall ifupdown2 \
      lvm2 thin-provisioning-tools postfix >/var/log/pve-install.log 2>&1; then
    tail -30 /var/log/pve-install.log; exit 1
  fi
  # LVM in the container does not wait for udev, which runs only on the host;
  # it makes its own device nodes.
  sed -i -e "s/^\(\s*\)# *udev_sync = .*/\1udev_sync = 0/" -e "s/^\(\s*\)# *udev_rules = .*/\1udev_rules = 0/" \
    -e "s/^\(\s*\)# *obtain_device_list_from_udev = .*/\1obtain_device_list_from_udev = 0/" /etc/lvm/lvm.conf
  lvmconfig activation/udev_sync | grep -qx "udev_sync=0"
  lvmconfig activation/udev_rules | grep -qx "udev_rules=0"
  lvmconfig devices/obtain_device_list_from_udev | grep -qx "obtain_device_list_from_udev=0"
  for s in pve-cluster pvedaemon pveproxy pvestatd pve-firewall; do systemctl restart "$s"; done
  # Proxmox starts QEMU with -no-shutdown: after a guest powers off, qmeventd
  # ends QEMU. Without it a VM shut down from inside never stops.
  systemctl enable --now qmeventd >/dev/null 2>&1 || true
  if ! systemctl is-active --quiet qmeventd; then
    systemctl status qmeventd --no-pager || true; journalctl -u qmeventd -n 30 --no-pager || true; exit 1
  fi
  for _ in $(seq 30); do pvesh get /version >/dev/null 2>&1 && break; sleep 2; done
  pvesh get /version >/dev/null
  pveversion; test -e /dev/kvm
  systemctl --failed --no-legend || true'

step "storage, SDN zone, firewall, API token"
truncate -s "${PVE_DATA_GIB}G" "$WORK/data.img"
loop="$(sudo losetup -f --show "$WORK/data.img")"
# The pool is made on the host, where LVM and udev work together; Proxmox
# in the container then makes, activates and removes thin volumes in it.
sudo pvcreate -q "$loop"
sudo vgcreate -q ci "$loop"
# udev on the host opens new volumes to probe them, and lvcreate then fails to
# deactivate them ("Manual intervention required"): start again from an empty
# VG. No spare metadata volume either; this pool never lives to be repaired.
for try in 1 2 3; do
  sudo udevadm settle || true
  sudo lvcreate -q -l 95%FREE --poolmetadataspare n --thinpool data ci && break
  [ "$try" -lt 3 ] || { echo "no thin pool after $try attempts" >&2; exit 1; }
  sudo udevadm settle || true
  sudo vgremove -q -f -y ci
  sudo vgcreate -q ci "$loop"
done
# From here only the container drives this VG: the host neither activates
# nor monitors it.
sudo vgchange -q --setautoactivation n ci
sudo vgchange -q --monitor n ci
sudo vgchange -q -an ci
pve "set -eu
  vgscan -q; vgchange -q -ay ci
  # What Proxmox will do with every disk; fail here, not in the suite.
  lvcreate -q -V 1G -T ci/data -n kurnik-probe
  lvchange -q -an ci/kurnik-probe
  lvchange -q -ay ci/kurnik-probe
  lvremove -q -y ci/kurnik-probe
  pvesm add lvmthin ci-thin --vgname ci --thinpool data --content images,rootdir
  pvesm set local --content iso,vztmpl,backup,snippets,import
  pvesh create /cluster/sdn/zones --zone kurnik --type simple --ipam pve
  pvesh set /cluster/sdn
  pvesh set /cluster/firewall/options --enable 1 --policy_in ACCEPT --policy_out ACCEPT
  pveum user add kurnik@pve --comment 'kurnik CI'
  pveum acl modify / --users kurnik@pve --roles Administrator" >&2
pve 'pveum user token add kurnik@pve ci --privsep 0 --output-format json' > token.json
python3 -I -c 'import json,sys; t=json.load(open(sys.argv[1])); print(t["full-tokenid"]+"="+t["value"])' \
  token.json > token
rm token.json
chmod 600 token

pve cat /etc/pve/pve-root-ca.pem > pve-root-ca.pem
cat > environment.yaml <<EOF
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: ci
spec:
  endpoint:
    urls: [https://$PVE_IP:8006]
    caBundle: |
$(sed 's/^/      /' pve-root-ca.pem)
  nodes: [pve]
  templatePool: kurnik-images
  storage: [ci-thin]
  network:
    zone: kurnik
    dnsServers: [1.1.1.1]
  vmidRange: { start: 7100, end: 7999 }
EOF

curl -fsS --cacert pve-root-ca.pem --retry 10 --retry-connrefused --retry-delay 2 "https://$PVE_IP:8006/api2/json/version" -H "Authorization: PVEAPIToken=$(cat token)" >/dev/null
step "Proxmox VE is ready at https://$PVE_IP:8006"
