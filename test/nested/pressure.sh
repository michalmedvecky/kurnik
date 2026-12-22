#!/usr/bin/env bash
# Every minute until it is stopped: what the machine waits for (pressure stall
# information, percent of the last minute), its disk, and the busiest programs.
set -uo pipefail
while sleep 60; do
  psi() { awk '/^some/ {sub("avg60=", "", $3); printf "%s", $3}' "/proc/pressure/$1"; }
  disk="$(iostat -dxy 5 1 2>/dev/null | awk '$1 ~ /^(sd|nvme|loop)/ && $NF > 5 {printf "%s util=%s ", $1, $NF}')"
  echo "$(date -u +%T) wait: cpu $(psi cpu) io $(psi io) memory $(psi memory); free $(free -m | awk '/Mem/ {print $7} /Swap/ {print "MiB, swap " $3}' | tr '\n' ' ')" \
    "$disk| $(top -bn2 -d3 -o %CPU | awk '/PID/ {n++; r=0; next} n==2 && r++ < 6 {printf "%s %s, ", $NF, $9}')"
done
