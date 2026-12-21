#!/usr/bin/env bash
# The commands of the page that the full runs did not cover, taken from the page itself.
set -u
page=test/install-docs-blind/install.md
ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i "$WORK/id_ed25519" root@192.0.2.10 \
  'qm create 500 --memory 2048 --name promised && qm create 501 --memory 4096 --name tpl && qm template 501'
sleep 25
block() { awk -v m="$1" '/^```/{ if (on) { if (b ~ m) { printf "%s", b; exit } on=0; b="" } else { on=1; b="" } next } on { b = b $0 "\n" }' "$page"; }
sed -e 's/pve1\.example\.com/192.0.2.10/; s/pve1/pve/g; s#storage/shared#storage/ci-thin#' <(block 'cat > pve.sh') > /tmp/check.sh
echo "== step 1 check"; bash /tmp/check.sh
echo "== sysctl, before"; sysctl fs.inotify.max_user_instances fs.inotify.max_user_watches
sudo sysctl -qw fs.inotify.max_user_instances=128
block 'for kv in' > /tmp/sysctl.sh; bash /tmp/sysctl.sh | grep '^fs.inotify'
echo "== after"; sysctl fs.inotify.max_user_instances fs.inotify.max_user_watches
