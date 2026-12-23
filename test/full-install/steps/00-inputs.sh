#!/usr/bin/env bash
# Step 0: the inputs, and what the later scripts share.
set -u
umask 022
mkdir -p ~/kurnik-install ~/logs
# The versions are the page's own, so a new release needs no change here.
page=$(cd "$(dirname "$0")/../../../docs" && pwd)/install.md
first() { grep -oE "$1" "$page" | head -n 1; }
cat > ~/kurnik-install/versions.sh <<EOF
KUBE=$(first '^KUBERNETES_VERSION=v[0-9.]+' | cut -d= -f2)
CLASS=$(first 'classRef: \{ name: standard-v[0-9.]+' | awk '{print $NF}')
CAPMOX_IMAGE=$(first 'capmox:v[0-9.]+-kurnik\.[0-9]+')
EOF
WEB_WORKERS=${WEB_WORKERS:-2}

cat > ~/kurnik-install/inputs.md <<EOF
| Input | Value |
| --- | --- |
| Proxmox API URL | https://192.0.2.10:8006 |
| Proxmox node(s) | pve |
| CA | ~/kurnik-install/pve-root-ca.pem |
| Administrator API token | in ~/kurnik-install/token |
| VMID block | 7000-7999 |
| Template VMID | 7001 |
| vmidRange | 7100-7999 |
| SDN zone | kurnik |
| Storage for disks | ci-thin |
| Storage with Import | local |
| DNS servers | 1.1.1.1 |
| Management host address | 192.0.2.1 |
| Proxmox node on the host's network | 192.0.2.10 |
| Tenant A subnet | 198.51.100.0/24, gateway 198.51.100.1 |
| Tenant B subnet | 203.0.113.0/24, gateway 203.0.113.1 |
| Environment name | lab |
| Owner groups | team-a-admins, team-b-admins |
| Machine sizes | the defaults of the class |
| Workers of cluster web | $WEB_WORKERS |
EOF

cat > ~/kurnik-install/lib.sh <<'EOF'
# Shared by the step scripts; sourced, not run.
# DEVIATION: ~/.bashrc returns early in a non-interactive shell, so PATH is set here.
export PATH="$HOME/.local/bin:/usr/local/go/bin:/usr/local/bin:$PATH"
export USER="${USER:-$(id -un)}" GIT_TERMINAL_PROMPT=0
unset KUBECONFIG
WEB_WORKERS=${WEB_WORKERS:-2}
WEB_NODES=$((WEB_WORKERS + 1))
FAILED=0
LOGS=$HOME/logs
mkdir -p "$LOGS"
ID=$(cat ~/kurnik-install/installation-id 2>/dev/null || true)
. ~/kurnik-install/versions.sh
[ -f ~/kurnik-install/pve.sh ] && . ~/kurnik-install/pve.sh

ok()  { echo "CHECK OK: $*"; }
bad() { echo "CHECK FAILED: $*"; FAILED=$((FAILED + 1)); }
die() { bad "$*"; exit 1; }
# Go no further in this step, but let the harness go on (to the uninstall at the end).
skip() { bad "$*; the rest of this step is skipped"; exit 0; }
expect() { # expect <what> <expected> <got>
  if [ "$2" = "$3" ]; then ok "$1: $3"; else bad "$1, expected '$2', got '$3'"; fi
}
logged() { # logged <name> <command...>: output to ~/logs, its end only on failure
  local name=$1 rc; shift
  "$@" >"$LOGS/$name.log" 2>&1; rc=$?
  if [ $rc -ne 0 ]; then echo "--- $name failed ($rc), end of its log:"; tail -n 20 "$LOGS/$name.log"; fi
  return $rc
}
until_ok() { # until_ok <seconds> <command...>: repeat a check that needs time
  local end=$((SECONDS + $1)) begin=$SECONDS; shift
  until "$@"; do
    [ $SECONDS -ge $end ] && return 1
    sleep 5
  done
  WAITED=$((SECONDS - begin))
}
apt_update() { # a fresh Ubuntu may still hold apt's lock
  local i
  for i in $(seq 1 20); do
    sudo apt-get update >"$LOGS/apt-update.log" 2>&1 && return 0
    sleep 15
  done
  tail -n 20 "$LOGS/apt-update.log"; return 1
}
ver_ge() { [ "$(printf '%s\n%s\n' "$2" "$1" | sort -V | head -n 1)" = "$2" ]; }
warnings() {
  echo "--- latest warning events"
  kubectl get events -A --field-selector type=Warning --sort-by=.lastTimestamp 2>&1 | tail -n 10 | cut -c1-250
}
operator_log() {
  echo "--- operator log"
  kubectl -n kurnik-system logs deploy/kurnik-controller-manager --tail=200 2>&1 | grep -iE 'error|refus|fail' | tail -n 8 | cut -c1-300
}
cluster_diag() { # cluster_diag <cluster> <tenant>
  clusterctl describe cluster "$1" -n "tenant-$2" 2>&1 | head -n 30 | cut -c1-200
  kubectl -n "tenant-$2" get cluster "$1" -o jsonpath='{.metadata.annotations.kurnik\.run/refused}{"\n"}'
  kubectl -n "tenant-$2" events --for "cluster/$1" 2>&1 | tail -n 5 | cut -c1-250
  kubectl -n "tenant-$2" get machines 2>&1 | cut -c1-200
  operator_log; warnings
}
console_url() { # console_url <log>: the address that kurnik console printed
  sed -nE 's|^The console is at (http://127\.0\.0\.1:4466/[0-9a-f]+/) .*|\1|p' "$LOGS/$1.log"
}
promq() {   # promq <tenant> '<PromQL>'
  kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/$1/prometheus/api/v1/query?query=$(jq -rn --arg q "$2" '$q|@uri')"
}
finish() {
  local rc=$?
  echo "- $(date -u +%FT%TZ) $(basename "$0"): exit $rc, $FAILED check(s) failed${ID:+, installation $ID}" >> ~/kurnik-install/progress.md
  echo "$(basename "$0"): $FAILED check(s) failed, $((SECONDS / 60)) min"
}
trap finish EXIT
EOF
. ~/kurnik-install/lib.sh

[ -n "$KUBE" ] && [ -n "$CLASS" ] && [ -n "$CAPMOX_IMAGE" ] || die "versions in docs/install.md, expected three, got '$KUBE' '$CLASS' '$CAPMOX_IMAGE'"
echo "from the page: $KUBE, $CLASS, $CAPMOX_IMAGE"
ok "inputs.md written, $WEB_WORKERS worker(s) for cluster web"
[ -s ~/kurnik-install/token ] || die "token, expected the file ~/kurnik-install/token, got none"
expect "mode of the token file" 600 "$(stat -c %a ~/kurnik-install/token)"
if [ "$(grep -c . ~/kurnik-install/token)" = 1 ] && grep -Eq '^[^@!=]+@[^@!=]+![^!=]+=.+$' ~/kurnik-install/token; then
  ok "the token file is one line user@realm!tokenname=secret"
else bad "token file, expected one line user@realm!tokenname=secret, got another format"; fi
exit 0
