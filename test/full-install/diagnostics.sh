#!/usr/bin/env bash
# Collects what explains a failed run, without touching the node VMs: the
# uninstall may still follow.
set -uo pipefail
COLLECT_GUEST=0 test/nested/collect.sh "$WORK/diagnostics"
cp "$WORK"/diagnostics/{summary,timing,events,pods,runner-load}.txt ~/transcripts/ || true
test/nested/annotate.sh "$WORK/diagnostics/summary.txt" 40
