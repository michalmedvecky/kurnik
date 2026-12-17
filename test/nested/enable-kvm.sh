#!/usr/bin/env bash
# Lets every user open /dev/kvm on a GitHub-hosted Linux runner, as GitHub
# documents for hardware-accelerated emulators, and fails without KVM.
set -euo pipefail
test -e /dev/kvm || { echo "this machine has no /dev/kvm" >&2; exit 1; }
echo 'KERNEL=="kvm", GROUP="kvm", MODE="0666", OPTIONS+="static_node=kvm"' |
  sudo tee /etc/udev/rules.d/99-kvm4all.rules >/dev/null
sudo udevadm control --reload-rules
sudo udevadm trigger --name-match=kvm
sudo apt-get update -q >/dev/null
