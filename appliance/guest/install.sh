#!/bin/bash
# Runs once inside the build VM (appliance/build.sh), as root, from the
# payload disk mounted at $1. Installs packages, copies the payload into the
# OS, enables the appliance's units, and leaves the OS as a clean image:
# cloud-init will run again, and machine ID and SSH host keys are made on the
# appliance's first boot. Prints KURNIK-BUILD-OK on success.
set -euxo pipefail
payload="${1:?usage: install.sh PAYLOAD-DIR}"
export DEBIAN_FRONTEND=noninteractive

# Runs from cloud-init's runcmd: never "cloud-init status --wait" here, it
# waits for this very script. apt-daily may hold the lock for a while.
apt-get -o DPkg::Lock::Timeout=600 update -q
apt-get -o DPkg::Lock::Timeout=600 install -yq --no-install-recommends docker.io qemu-guest-agent
# Unattended security updates are on in the Ubuntu cloud image; keep it so.
systemctl is-enabled unattended-upgrades

install -m 0755 "$payload"/bin/* /usr/local/bin/
cp -R --no-preserve=ownership "$payload"/rootfs/. /
chmod 0755 /usr/local/sbin/kurnik-appliance-*
install -d -m 0755 /etc/kurnik /etc/issue.d /opt/kurnik/images
install -m 0644 "$payload"/appliance.env /etc/kurnik/appliance.env
install -m 0644 "$payload"/images/*.tar /opt/kurnik/images/
install -d -m 0700 /root/.kube /var/lib/kurnik-appliance

# The user kurnik exists without cloud-init too, so that an SSH key given on
# the console (kurnik-appliance-network) has someone to sign in as. No
# password; sudo without one.
useradd -m -s /bin/bash -c "kurnik appliance" -G sudo,docker kurnik
passwd -l kurnik
echo 'kurnik ALL=(ALL) NOPASSWD:ALL' >/etc/sudoers.d/90-kurnik
chmod 0440 /etc/sudoers.d/90-kurnik
visudo -cf /etc/sudoers.d/90-kurnik

systemctl daemon-reload
systemctl enable docker.service qemu-guest-agent.service \
  kurnik-appliance-disk.service kurnik-appliance-images.service \
  kurnik-appliance-kind.service kurnik-appliance-network.service kurnik-appliance-banner.service \
  kurnik-backup.timer
if /usr/local/bin/kurnik setup --help >/dev/null 2>&1; then
  systemctl enable kurnik-setup.service
  echo "kurnik setup found: the setup wizard is enabled"
else
  echo "this kurnik has no setup command yet: the setup wizard stays disabled"
fi

# A software bill of materials of the OS and everything installed, made here
# where the root file system is the appliance's own.
if [ -x "$payload/tools/syft" ]; then
  "$payload/tools/syft" scan dir:/ -q --source-name kurnik-appliance \
    --exclude './proc/**' --exclude './sys/**' --exclude './dev/**' --exclude './run/**' \
    --exclude './mnt/**' --exclude './tmp/**' -o spdx-json="$payload/out/sbom-os.spdx.json"
fi

# What the image must not carry: Docker's build-time state (the appliance's
# lives on the data disk), apt caches, logs, identity.
systemctl stop docker.service docker.socket containerd.service
rm -rf /var/lib/docker/* /var/lib/containerd/*
apt-get clean
rm -rf /var/lib/apt/lists/*
rm -f /etc/ssh/ssh_host_*
rm -f /etc/netplan/50-cloud-init.yaml
cloud-init clean --logs --seed --machine-id
journalctl --rotate && journalctl --vacuum-time=1s
find /var/log -type f -name '*.log' -exec truncate -s 0 {} +
rm -rf /root/.cache /home/*/.cache /tmp/* /var/tmp/*
fstrim -av || true
echo KURNIK-BUILD-OK
