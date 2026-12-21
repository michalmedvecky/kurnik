#!/usr/bin/env bash
# Runs one step script and shows its transcript as notices (at most three
# pieces: the start and the end), for a reader who cannot see the logs.
set -uo pipefail
script="${1:?}"; name="$(basename "$script" .sh)"
mkdir -p "$HOME/transcripts"; log="$HOME/transcripts/$name.log"
start=$(date +%s)
timeout "${STEP_TIMEOUT:-7200}" bash "$script" > "$log" 2>&1 < /dev/null
rc=$?
echo "[harness] $name: exit $rc after $(($(date +%s) - start)) s; $(free -m | awk '/^Mem/{printf "avail %s MiB", $7} /^Swap/{printf ", swap used %s MiB", $3}'); $(df -h --output=avail /mnt | tail -1 | tr -d ' ') free on /mnt" >> "$log"
cat "$log"
python3 -I - "$log" "$name" "$rc" <<'P'
import sys
s = open(sys.argv[1], errors="replace").read()
n = 3500
parts = [s[i:i+n] for i in range(0, len(s), n)]
if len(parts) > 3:
    parts = [s[:n], "[cut]\n" + s[-2*n:-n], s[-n:]]
kind = "notice" if sys.argv[3] == "0" else "error"
for i, p in enumerate(parts):
    p = p.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")
    print(f"::{kind} title={sys.argv[2]} {i+1}/{len(parts)}::{p}")
P
exit $rc
