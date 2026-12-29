#!/usr/bin/env bash
# Collects what explains a failed run. It only reads in the node VMs: the
# uninstall may still follow.
set -uo pipefail
COLLECT_GUEST=0 test/nested/collect.sh "$WORK/diagnostics"
cp "$WORK"/diagnostics/{summary,timing,events,pods,runner-load}.txt ~/transcripts/ || true
test/nested/annotate.sh "$WORK/diagnostics/summary.txt" 40
# When an API's address was away: did kube-vip lose its lease, was etcd slow?
ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -i "$WORK/id_ed25519" root@192.0.2.10 '
  for id in $(qm list | awk "\$1 >= 7100 && \$2 ~ /-cp-/ && \$3 == \"running\" {print \$1}"); do
    echo "== VM $id"
    timeout 40 qm guest exec $id --timeout 30 -- sh -c "
      uptime; ip -br -4 a
      for c in kube-apiserver etcd kube-vip; do
        crictl ps -a --name \$c 2>/dev/null | tail -n +2 | cut -c1-150
        for i in \$(crictl ps -a -q --name \$c 2>/dev/null | head -2); do
          crictl logs --tail 5000 \$i 2>&1 | grep -iE \"lease|leader|slow|took too long|vip|fatal\" | tail -5 | cut -c1-160
        done
      done" 2>/dev/null | perl -MJSON -0777 -ne "print eval { decode_json(\$_)->{q(out-data)} } // qq(no answer from the guest agent\n)"
  done' > "$WORK/diagnostics/control-planes.txt" 2>&1
cp "$WORK/diagnostics/control-planes.txt" ~/transcripts/ || true
test/nested/annotate.sh "$WORK/diagnostics/control-planes.txt" 60
exit 0
