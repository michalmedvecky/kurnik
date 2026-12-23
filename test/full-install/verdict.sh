#!/usr/bin/env bash
# Fails if a check failed in any step, or if a step did not run to its end; with
# `so-far`, only the uninstall may be missing.
set -uo pipefail
cd "$(dirname "$0")/steps" || exit 1
rc=0
for s in *.sh; do
  [ "${1:-}" = so-far ] && [ "$s" = 15-uninstall.sh ] && continue
  log=$HOME/transcripts/${s%.sh}.log
  if [ ! -s "$log" ]; then echo "::error::step ${s%.sh} did not run"; rc=1; continue; fi
  grep -q "^\[harness\] ${s%.sh}: exit 0 " "$log" || { echo "::error::step ${s%.sh} ended early"; rc=1; }
  while IFS= read -r l; do echo "::error title=${s%.sh}::$l"; rc=1; done < <(grep '^CHECK FAILED' "$log")
done
echo "$(cat "$HOME"/transcripts/*.log | grep -c '^CHECK OK') checks passed"
exit $rc
