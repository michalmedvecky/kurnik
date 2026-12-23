#!/usr/bin/env bash
# What the page's reader does not do: the Proxmox under the installation.
set -euo pipefail
sudo rm -rf /usr/local/lib/android /usr/share/dotnet /opt/ghc /usr/local/.ghcup \
  /usr/share/swift /usr/local/share/boost /opt/hostedtoolcache/CodeQL
sudo docker image prune -af >/dev/null
sudo mkdir -p "$WORK/logs" && sudo chown -R "$USER" "$WORK" /mnt
df -h / /mnt; free -m
test/nested/enable-kvm.sh
sudo apt-get install -yq lvm2 thin-provisioning-tools >/dev/null
# The pool's file grows to its full size, for the space of deleted disks is
# used again only then, and a restore replaces every node: 60 GiB hold the five
# nodes and leave the runner room.
if ! PVE_DATA_GIB=60 test/nested/pve-up.sh > "$WORK/logs/40-pve.log" 2>&1; then
  test/nested/annotate.sh "$WORK/logs/40-pve.log" 60; exit 1
fi
# The machines ask for 32 GiB and this runner has 16. Proxmox here says it has
# 64, so that placement goes as on a node of that size; what the guests really
# touch must fit into the runner's memory and swap.
docker exec pve sh -c 'sed -e "s/^MemTotal:.*/MemTotal:       67108864 kB/" -e "s/^MemFree:.*/MemFree:        62914560 kB/" \
  -e "s/^MemAvailable:.*/MemAvailable:   62914560 kB/" /proc/meminfo > /run/meminfo && mount --bind /run/meminfo /proc/meminfo'
sudo fallocate -l 16G /mnt/full.swap && sudo chmod 600 /mnt/full.swap
sudo mkswap /mnt/full.swap >/dev/null && sudo swapon /mnt/full.swap
echo 1 | sudo tee /sys/kernel/mm/ksm/run >/dev/null
docker update --memory 10g --memory-swap 26g --cpu-shares 512 pve
# Guests give back their page cache when memory is short (Proxmox's balloon
# device reports free pages to the host).
cat > /tmp/reclaim.sh <<'R'
while sleep 120; do
  used=$(awk '/^anon /{print int($2/1048576)}' /sys/fs/cgroup/system.slice/docker-$(docker inspect -f '{{.Id}}' pve).scope/memory.stat)
  [ "${used:-0}" -gt 8000 ] || continue
  docker exec pve sh -c 'for i in $(qm list | awk "/running/{print \$1}"); do timeout 20 qm guest exec $i -- sh -c "echo 1 > /proc/sys/vm/drop_caches; echo 1 > /proc/sys/vm/compact_memory" >/dev/null 2>&1; done'
  echo "$(date -u +%T) anon $used MiB, caches dropped"
done
R
nohup setsid bash /tmp/reclaim.sh > /tmp/reclaim.log 2>&1 < /dev/null &
# Step 3 has to add these itself.
sudo ip route del 198.51.100.0/24; sudo ip route del 203.0.113.0/24
echo "::add-mask::$(cut -d= -f2- "$WORK/token")"
(umask 077; mkdir -p ~/kurnik-install; cp "$WORK/token" ~/kurnik-install/token)
cp "$WORK/pve-root-ca.pem" ~/kurnik-install/
rm "$WORK/environment.yaml"
