#!/usr/bin/env bash
# install.md step 2 (second half of "Install:") - prerequisites of the node image build.
set -u
mkdir -p ~/logs
echo "host: $(. /etc/os-release; echo "$PRETTY_NAME") $(uname -m), $(nproc) CPUs, $(free -g | awk '/^Mem/{print $2}') GiB memory, $(df -BG --output=avail ~ | tail -1 | tr -d ' ') free"
# Which of the tools are here before we install anything (shows what the page's list must cover).
for t in git make curl jq unzip python3 pip3 qemu-system-x86_64 qemu-img xorriso; do
  command -v "$t" >/dev/null && echo "present before: $t" || echo "missing before: $t"
done
# DEVIATION: the page gives names, no install commands. "qemu" is not an installable package on
# Ubuntu 24.04; qemu-system-x86 is the closest. make, curl and jq come from the list for the management host.
sudo apt-get update >~/logs/apt-update.log 2>&1 || { echo "CHECK FAILED: apt-get update"; tail -20 ~/logs/apt-update.log; }
sudo DEBIAN_FRONTEND=noninteractive apt-get install -y qemu-system-x86 qemu-utils xorriso python3-venv git make curl jq \
  >~/logs/apt-install.log 2>&1 || { echo "CHECK FAILED: apt-get install"; tail -20 ~/logs/apt-install.log; exit 1; }

# "access to /dev/kvm (the user in group kvm)"
[ -e /dev/kvm ] || { echo "CHECK FAILED: /dev/kvm, expected a device, got nothing"; exit 1; }
sudo usermod -aG kvm "$(id -un)"   # DEVIATION: the page names the group, not the command
ls -l /dev/kvm
if sg kvm -c 'test -r /dev/kvm -a -w /dev/kvm'; then
  echo "CHECK OK: /dev/kvm is usable through group kvm"
else
  echo "CHECK FAILED: /dev/kvm through group kvm, expected read and write, got none"
  sudo chmod 666 /dev/kvm          # DEVIATION: last resort on a throwaway machine
fi
for t in qemu-system-x86_64 qemu-img xorriso git make; do
  command -v "$t" >/dev/null && echo "CHECK OK: $t" || echo "CHECK FAILED: $t, expected on PATH, got nothing"
done
