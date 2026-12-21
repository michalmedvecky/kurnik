#!/usr/bin/env bash
# install.md step 0: the inputs.
set -u
# DEVIATION: the page creates ~/kurnik-install only in step 1, but the inputs (and SKILL.md's inputs.md) need it now.
mkdir -p ~/kurnik-install ~/logs
cat > ~/kurnik-install/inputs.md <<'EOF'
| Input | Value |
| --- | --- |
| Proxmox API URL | https://192.0.2.10:8006 |
| Proxmox node(s) | pve |
| CA | none, self-signed (insecureSkipVerify) |
| Administrator API token | in ~/kurnik-install/token |
| VMID block, template, vmidRange | 7000-7999, 7001, 7100-7999 |
| SDN zone | kurnik |
| Storage for disks | ci-thin |
| Storage with content Import | local |
| DNS servers for nodes | 1.1.1.1 |
| Management host address | 192.0.2.1 |
| Proxmox node on the host's network | 192.0.2.10 |
| Tenant A subnet | 198.51.100.0/24, gateway 198.51.100.1 |
| Tenant B subnet | 203.0.113.0/24, gateway 203.0.113.1 |
| Owner groups | team-a-admins, team-b-admins |
| Environment name | lab |
| Memory of every cluster VM | 3 GiB |
EOF
# Helpers of these scripts, not part of the page.
cat > ~/kurnik-install/lib.sh <<'EOF'
export PATH="$HOME/.local/bin:/usr/local/bin:/usr/local/go/bin:$PATH"   # DEVIATION: the page only says ~/.local/bin must be on PATH
export GIT_TERMINAL_PROMPT=0
mkdir -p ~/logs
STEP=$(basename "$0" .sh)
ok()  { echo "CHECK OK: $1"; echo "- $STEP: ok: $1" >> ~/kurnik-install/progress.md; }
bad() { echo "CHECK FAILED: $1, expected: $2, got: ${3:-nothing}"; echo "- $STEP: FAILED: $1" >> ~/kurnik-install/progress.md; }
eq()  { if [ "$2" = "$3" ]; then ok "$1 = $3"; else bad "$1" "$2" "$3"; fi; }
has() { case "$3" in *"$2"*) ok "$1";; *) bad "$1" "output with '$2'" "$(printf '%s' "$3" | head -c 600)";; esac; }
run() { local log=~/logs/$1.log; shift; "$@" >"$log" 2>&1 </dev/null || { echo "failed: $*"; tail -20 "$log"; return 1; }; }
diag_cluster() {   # <tenant> <cluster>: the commands of troubleshooting.md, cut short
  echo "--- diagnostics for $2 of $1"
  clusterctl describe cluster "$2" -n "tenant-$1" 2>&1 | cut -c1-200 | head -40
  kubectl -n "tenant-$1" get cluster "$2" -o jsonpath='{.metadata.annotations.kurnik\.run/refused}{"\n"}'
  kubectl -n "tenant-$1" events --for "cluster/$2" 2>&1 | tail -10 | cut -c1-300
  kubectl -n "tenant-$1" get machines 2>&1 | head -10
  kubectl get events -A --field-selector type=Warning --sort-by=.lastTimestamp 2>&1 | tail -12 | cut -c1-300
  kubectl -n kurnik-system logs deploy/kurnik-controller-manager --tail=15 2>&1 | cut -c1-300
}
promq() {   # promq <tenant> '<PromQL>'  (step 13 of the page)
  kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/$1/prometheus/api/v1/query?query=$(jq -rn --arg q "$2" '$q|@uri')"
}
EOF
[ -s ~/kurnik-install/inputs.md ] && echo "CHECK OK: inputs written (the page has no check for this step)"
