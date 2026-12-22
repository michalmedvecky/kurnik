#!/usr/bin/env bash
# Shows the last lines of a log as one annotation on the run, for readers who
# see the checks but not the logs: an error, or what LEVEL says.
set -uo pipefail
file="${1:?usage: annotate.sh FILE [LINES]}"
[ -f "$file" ] || exit 0
tail -n "${2:-40}" "$file" | cut -c1-300 | python3 -I -c '
import sys
s = sys.stdin.read()[-3500:].replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")
print("::" + sys.argv[2] + " title=" + sys.argv[1] + "::" + s)' "$(basename "$file")" "${LEVEL:-error}"
