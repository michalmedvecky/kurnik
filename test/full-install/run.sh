#!/usr/bin/env bash
# Runs one step script and shows its transcript as notices (at most three
# pieces: the start and the end), for a reader who cannot see the logs.
set -uo pipefail
script="${1:?}"; name="$(basename "$script" .sh)"
mkdir -p "$HOME/transcripts"; log="$HOME/transcripts/$name.log"
start=$(date +%s)
# A runner that thrashes is lost with everything it had to say: end the step
# while there is still something left to say it with.
( low=0; echo 500 | sudo tee /proc/self/oom_score_adj >/dev/null
  while sleep 15; do
    p=$(awk '/^full/{sub("avg60=","",$3); print int($3)}' /proc/pressure/memory); d=$(df --output=avail -BG /mnt | tail -1 | tr -dc 0-9)
    if [ "${p:-0}" -ge 50 ] || [ "$d" -lt 4 ]; then low=$((low+1)); else low=0; fi
    if [ $low -ge 8 ]; then
      { echo "[harness] machine exhausted: memory pressure $p%, $d GiB of disk"; free -m; docker stats --no-stream --format '{{.Name}} {{.MemUsage}} {{.CPUPerc}}'; ps -eo rss,comm --sort=-rss | head -8; } >> "$log"
      pkill -TERM -f "^timeout .*$script"; exit
    fi
  done ) & dog=$!
timeout "${STEP_TIMEOUT:-7200}" bash "$script" > "$log" 2>&1 < /dev/null
rc=$?
kill $dog 2>/dev/null
echo "[harness] $name: exit $rc after $(($(date +%s) - start)) s; $(free -m | awk '/^Mem/{printf "avail %s MiB", $7} /^Swap/{printf ", swap used %s MiB", $3}'); $(df -h --output=avail /mnt | tail -1 | tr -d ' ') free on /mnt" >> "$log"
{ docker stats --no-stream --format '[harness] {{.Name}} {{.MemUsage}} {{.CPUPerc}}' 2>/dev/null | head -4; } >> "$log"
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
