#!/usr/bin/env bash
# Step 2 (packages of the machine that builds the node image) and the clone of step 4.
set -u
mkdir -p ~/logs
export GIT_TERMINAL_PROMPT=0
FAILED=0
ok()  { echo "CHECK OK: $*"; }
bad() { echo "CHECK FAILED: $*"; FAILED=$((FAILED + 1)); }

# DEVIATION: the page's block for this machine has no `apt-get update`; a fresh machine
# may have empty package lists. Retried, because a fresh Ubuntu may still hold the lock.
for i in $(seq 1 20); do
  if sudo apt-get update >~/logs/apt-update.log 2>&1; then break; fi
  echo "apt-get update failed (attempt $i), waiting"; sleep 15
done
# DEVIATION: noninteractive and a lock timeout, since nobody answers prompts here.
if ! sudo DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get -o DPkg::Lock::Timeout=600 install -y \
  git make curl jq unzip qemu-system-x86 qemu-utils xorriso python3-venv >~/logs/apt-install.log 2>&1; then
  tail -n 20 ~/logs/apt-install.log
  echo "CHECK FAILED: packages, expected an installation without errors, got the output above"; exit 1
fi
# DEVIATION: USER may be unset in a non-login shell.
sudo usermod -aG kvm "${USER:-$(id -un)}"

if [ -e /dev/kvm ]; then ok "/dev/kvm exists: $(stat -c '%A %U:%G' /dev/kvm)"
else echo "CHECK FAILED: KVM, expected /dev/kvm, got none"; exit 1; fi

# DEVIATION: guarded, so that a second run does not fail on an existing clone.
if [ ! -d ~/src/kurnik/.git ]; then
  git clone https://github.com/michalmedvecky/kurnik ~/src/kurnik >~/logs/clone.log 2>&1 ||
    { tail -n 20 ~/logs/clone.log; echo "CHECK FAILED: git clone of kurnik"; exit 1; }
fi
if [ -x ~/src/kurnik/test/nested/node-image.sh ]; then ok "test/nested/node-image.sh is there and executable"
else bad "test/nested/node-image.sh, expected an executable file, got: $(ls -l ~/src/kurnik/test/nested/node-image.sh 2>&1)"; fi
echo "CPUs $(nproc), memory $(free -g | awk '/^Mem:/{print $2}') GiB, free disk $(df -h --output=avail ~ | tail -1)"
echo "done, $FAILED check(s) failed"
exit 0
