#!/usr/bin/env bash
# End-to-end test of the appliance (issue #134) on the throwaway Proxmox of
# pve-up.sh: creates the appliance VM from IMAGE with the qm command of
# docs/appliance.md, drives the setup wizard's API as a browser would
# (setup code from the guest agent, certificate check, token, discovery,
# kurnik init, token deletion), makes a tenant in the installed kurnik, then
# runs the upgrade mode of the wizard. Usage:
#
#   test/nested/appliance-e2e.sh IMAGE.qcow2
#
# Needs: pve-up.sh run before (WORK holds its key and token), curl, jq, ssh.
set -euo pipefail
trap 'echo "appliance-e2e.sh: line $LINENO failed: $BASH_COMMAND" >&2' ERR

IMAGE="$(realpath "${1:?usage: appliance-e2e.sh IMAGE.qcow2}")"
WORK="${WORK:-/mnt/kurnik-ci}"
PVE_IP=192.0.2.10
VMID=7050
NET=203.0.113 # the appliance's own vnet, routed by pve-up.sh through Proxmox
ADDR="$NET.10"
WIZ="https://$ADDR"
JAR="$WORK/wizard.cookies"
LOG="$WORK/logs"
mkdir -p "$LOG"

step() { printf '\n==> %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
pve() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 \
  -i "$WORK/id_ed25519" "root@$PVE_IP" "$@"; }
vm() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -o BatchMode=yes \
  -i "$WORK/id_ed25519" "kurnik@$ADDR" "$@"; }
# api METHOD PATH [JSON]: one call to the wizard, as its page makes it.
# Prints the answer; fails on an HTTP error unless ALLOW_FAIL is set.
api() {
  local out code data=()
  [ $# -lt 3 ] || data=(--data "$3")
  out="$(curl -sk -b "$JAR" -c "$JAR" -X "$1" "$WIZ$2" -H 'Content-Type: application/json' \
    -H 'X-Kurnik-Setup: 1' "${data[@]}" -w '\n%{http_code}')"
  code="${out##*$'\n'}"
  out="${out%$'\n'*}"
  if [ "${code:0:1}" != 2 ] && [ -z "${ALLOW_FAIL:-}" ]; then
    fail "$1 $2: HTTP $code $out"
  fi
  printf '%s' "$out"
}
token_id() { cut -d= -f1 "$WORK/$1"; }

# new_token NAME: an administrator token that expires in an hour, made as
# docs/appliance.md says, written to $WORK/NAME.
new_token() {
  pve "pveum user add kurnik-setup@pve 2>/dev/null || true
    pveum acl modify / --users kurnik-setup@pve --roles Administrator
    pveum user token add kurnik-setup@pve $1 --privsep 0 --expire \$(( \$(date +%s) + 3600 )) --output-format json" |
    jq -r '."full-tokenid" + "=" + .value' >"$WORK/$1"
  chmod 600 "$WORK/$1"
}

# sign_in: reads the setup code through the guest agent and signs in.
sign_in() {
  local code
  rm -f "$JAR"
  code="$(pve "pvesh get /nodes/pve/qemu/$VMID/agent/file-read --file /var/lib/kurnik-appliance/code --output-format json" |
    jq -r .content | tr -d '\n')"
  [[ "$code" =~ ^[a-z]+(-[a-z]+){5}$ ]] || fail "no setup code on the appliance: '$code'"
  ALLOW_FAIL=1 api POST /api/login '{"code":"wrong-wrong-wrong-wrong-wrong-wrong"}' | grep -q 'wrong setup code' ||
    fail "a wrong code was not refused"
  sleep 1.1 # one try a second
  api POST /api/login "$(jq -nc --arg c "$code" '{code:$c}')" >/dev/null
}

# connect TOKEN-FILE: the certificate step, then the token.
connect() {
  local cert fp
  cert="$(api POST /api/proxmox/certificate "{\"url\":\"$PVE_IP\"}")"
  fp="$(jq -r .fingerprint <<<"$cert")"
  [ "$(jq -r .verified <<<"$cert")" = false ] || fail "the self-signed certificate was trusted: $cert"
  ALLOW_FAIL=1 api POST /api/proxmox "$(jq -nc --rawfile t "$WORK/$1" '{url:"192.0.2.10",token:($t|rtrimstr("\n"))}')" |
    grep -q 'neither trusted' || fail "the token was sent without a confirmed certificate"
  api POST /api/proxmox "$(jq -nc --rawfile t "$WORK/$1" --arg fp "$fp" \
    '{url:"192.0.2.10",token:($t|rtrimstr("\n")),fingerprint:$fp}')" | jq -c .
}

# run_init JSON LOGFILE: starts kurnik init and follows it to the end.
run_init() {
  local next=0 r start=$SECONDS
  api POST /api/install "$1" >/dev/null
  while :; do
    r="$(api GET "/api/install?from=$next")"
    jq -r '.lines[]' <<<"$r" | tee -a "$2"
    next="$(jq -r .next <<<"$r")"
    case "$(jq -r .state <<<"$r")" in
      succeeded) echo "kurnik init took $((SECONDS - start)) s"; return ;;
      failed) fail "kurnik init failed: $(jq -r .error <<<"$r")" ;;
    esac
    ((SECONDS - start < 2400)) || fail "kurnik init did not end in 40 minutes"
    sleep 5
  done
}

# finish TOKEN-FILE: the token is refused for good, then setup ends.
finish() {
  local r user name
  r="$(api POST /api/finish)"
  [ "$(jq -r .tokenDeleted <<<"$r")" = false ] || fail "setup ended while the token still worked: $r"
  user="$(token_id "$1" | cut -d'!' -f1)"; name="$(token_id "$1" | cut -d'!' -f2)"
  jq -r .deleteCommand <<<"$r" | grep -qx "pveum user token remove $user $name" ||
    fail "unexpected delete command: $r"
  pve "pveum user token remove $user $name"
  r="$(api POST /api/finish)"
  [ "$(jq -r .tokenDeleted <<<"$r")" = true ] || fail "setup did not see the token deleted: $r"
  sleep 5
  ! vm systemctl is-active --quiet kurnik-setup || fail "kurnik setup still runs after the end"
  vm sudo test -f /var/lib/kurnik-appliance/setup-done || fail "no setup-done"
  ! vm sudo test -e /var/lib/kurnik-appliance/code || fail "the setup code outlived setup"
  vm sudo grep -rq "$(cut -d= -f2 "$WORK/$1")" /var/lib/kurnik-appliance /etc /root 2>/dev/null &&
    fail "the token's secret is on the appliance's disk"
  true
}

step "A network for the appliance: vnet kapp, $NET.0/24"
pve "set -eu
  pvesh create /cluster/sdn/vnets --vnet kapp --zone kurnik
  pvesh create /cluster/sdn/vnets/kapp/subnets --subnet $NET.0/24 --type subnet --gateway $NET.1 --snat 1
  pvesh set /cluster/sdn
  for _ in \$(seq 30); do ip link show kapp >/dev/null 2>&1 && break; sleep 2; done
  ip link show kapp >/dev/null"

step "Create the appliance VM as docs/appliance.md does"
# /var/lib/vz of Proxmox is $WORK/vz; Proxmox made import/ there as root.
sudo mkdir -p "$WORK/vz/import"
sudo cp "$IMAGE" "$WORK/vz/import/kurnik-appliance.qcow2"
pve "set -eu
  qm create $VMID --name kurnik-appliance --ostype l26 --cores 4 --memory 6144 --scsihw virtio-scsi-single \
    --scsi0 ci-thin:0,import-from=local:import/kurnik-appliance.qcow2 --scsi1 ci-thin:40 --boot order=scsi0 \
    --net0 virtio,bridge=kapp --agent 1 --ide2 ci-thin:cloudinit --ipconfig0 ip=$ADDR/24,gw=$NET.1 \
    --nameserver 1.1.1.1 --ciuser kurnik --sshkeys /dev/stdin" <"$WORK/id_ed25519.pub"
start=$SECONDS
pve "qm start $VMID"
until curl -sk -o /dev/null "$WIZ/"; do
  ((SECONDS - start < 600)) || fail "the wizard does not answer 600 s after start"
  sleep 5
done
echo "wizard answers $((SECONDS - start)) s after start"
vm sudo cat /etc/issue.d/50-kurnik-setup.issue | tee "$LOG/a-banner.txt"
grep -q "https://$ADDR/" "$LOG/a-banner.txt" || fail "the banner does not show the wizard's address"

step "Sign in and connect to Proxmox"
[ "$(ALLOW_FAIL=1 api GET /api/state | jq -r .error)" != null ] || fail "the wizard answered without a session"
sign_in
new_token setup1
connect setup1

step "Discover and install"
d="$(api GET /api/discover)"
jq -c . <<<"$d"
jq -e '.nodes == ["pve"] and (.storages | map(.id) | index("ci-thin")) and (.zones | index("kurnik"))' <<<"$d" >/dev/null ||
  fail "discovery missed the node, the storage or the zone"
run_init "$(jq -nc --argjson r "$(jq .vmidRange <<<"$d")" '{name:"ci", nodes:["pve"], storage:["ci-thin"],
  zone:"kurnik", templatePool:"kurnik-images", dnsServers:["1.1.1.1"], vmidStart:$r.start, vmidEnd:$r.end,
  monitoringSeries:100000}')" "$LOG/a-init.log"
finish setup1
pve "qm config $VMID" | grep -q '^tags:.*kurnik-appliance' || fail "the appliance VM is not tagged"
pve "pveum user token list kurnik-setup@pve --output-format json" | jq -e 'length == 0' >/dev/null ||
  fail "a setup token is left"

step "The installed kurnik makes a tenant"
# ssh hands the remote shell one string: no shell syntax in these arguments.
vm sudo -H kubectl wait proxmoxenvironment/ci --for=condition=Ready --timeout=1m ||
  fail "environment ci is not Ready"
vm sudo -H kubectl apply -f - <<'EOF'
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: team-a}
spec:
  environmentName: ci
  quota: {vcpus: 4, memoryGiB: 8, diskGiB: 40, clusters: 1}
  owners: ["group:team-a-admins"]
  network:
    subnets:
    - cidr: 198.51.100.0/24
      gateway: 198.51.100.1
      addresses: [198.51.100.20-198.51.100.99]
    snat: true
  storage: [ci-thin]
EOF
vm sudo -H kubectl wait tenant/team-a --for=condition=Ready --timeout=5m

step "Upgrade mode: an older version recorded, a new token, kurnik init again"
vm "echo v0.0.1 | sudo tee /var/lib/kurnik-appliance/installed-version >/dev/null; sudo systemctl restart kurnik-setup"
start=$SECONDS
until vm sudo test -s /var/lib/kurnik-appliance/code; do
  ((SECONDS - start < 120)) || fail "no setup code in upgrade mode"
  sleep 2
done
sign_in
st="$(api GET /api/state)"
jq -e '.upgrade == true and .installedVersion == "v0.0.1" and .endpoint == "https://192.0.2.10:8006"' <<<"$st" >/dev/null ||
  fail "not in upgrade mode: $st"
new_token setup2
connect setup2
env_before="$(vm sudo sha256sum /var/lib/kurnik-appliance/environment.yaml)"
run_init '{}' "$LOG/a-upgrade.log"
[ "$(vm sudo sha256sum /var/lib/kurnik-appliance/environment.yaml)" = "$env_before" ] ||
  fail "the upgrade changed environment.yaml"
finish setup2
[ "$(vm sudo cat /var/lib/kurnik-appliance/installed-version)" = "$(vm kurnik version | cut -d' ' -f2)" ] ||
  fail "the upgrade did not record the version"
vm sudo -H kubectl wait tenant/team-a --for=condition=Ready --timeout=5m

printf '\nAppliance end-to-end test passed.\n'
