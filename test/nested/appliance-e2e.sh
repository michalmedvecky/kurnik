#!/usr/bin/env bash
# End-to-end test of the appliance (issue #134) on the throwaway Proxmox of
# pve-up.sh: creates the appliance VM from IMAGE with the qm command of
# docs/appliance.md, drives the setup wizard's API as a browser would
# (setup code from the guest agent, certificate check, token, discovery,
# kurnik init, token deletion), makes a tenant in the installed kurnik, then
# upgrades it as docs/appliance.md says: the OS disk replaced (by the same
# image, with an older version recorded on the data disk), the wizard in
# upgrade mode, and a second tenant afterwards. Not covered here: a workload
# cluster and uploading through the Proxmox API (see the README). Usage:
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
  grep -q 'wrong setup code' <<<"$(ALLOW_FAIL=1 api POST /api/login '{"code":"wrong-wrong-wrong-wrong-wrong-wrong"}')" ||
    fail "a wrong code was not refused"
  sleep 1.1 # one try a second
  api POST /api/login "$(jq -nc --arg c "$code" '{code:$c}')" >/dev/null
}

# connect TOKEN-FILE: the certificate step, then the token.
connect() {
  local cert fp
  cert="$(api POST /api/proxmox/certificate "{\"url\":\"$PVE_IP\"}")"
  fp="$(jq -r .fingerprint <<<"$cert")"
  # What the person compares: the fingerprint the wizard shows against the
  # one Proxmox reports for its own certificate.
  pve "pvesh get /nodes/pve/certificates/info --output-format json" |
    jq -e --arg fp "$fp" 'map(.fingerprint | ascii_upcase) | index($fp | ascii_upcase)' >/dev/null ||
    fail "the wizard shows fingerprint $fp, which no Proxmox certificate has"
  [ "$(jq -r .verified <<<"$cert")" = false ] || fail "the self-signed certificate was trusted: $cert"
  grep -q 'neither trusted' <<<"$(ALLOW_FAIL=1 api POST /api/proxmox \
    "$(jq -nc --rawfile t "$WORK/$1" --arg u "$PVE_IP" '{url:$u,token:($t|rtrimstr("\n"))}')")" || fail "the token was sent without a confirmed certificate"
  api POST /api/proxmox "$(jq -nc --rawfile t "$WORK/$1" --arg fp "$fp" --arg u "$PVE_IP" \
    '{url:$u,token:($t|rtrimstr("\n")),fingerprint:$fp}')" | jq -c .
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
  local r user name cmd
  r="$(api POST /api/finish)"
  [ "$(jq -r .tokenDeleted <<<"$r")" = false ] || fail "setup ended while the token still worked: $r"
  user="$(token_id "$1" | cut -d'!' -f1)"; name="$(token_id "$1" | cut -d'!' -f2)"
  cmd="$(jq -r .deleteCommand <<<"$r")"
  grep -qx "pveum user token remove $user $name" <<<"$cmd" || fail "unexpected delete command: $r"
  pve "set -eu; $cmd" # as printed, as the person runs it
  r="$(api POST /api/finish)"
  [ "$(jq -r .tokenDeleted <<<"$r")" = true ] || fail "setup did not see the token deleted: $r"
  sleep 5
  ! vm systemctl is-active --quiet kurnik-setup || fail "kurnik setup still runs after the end"
  vm sudo test -f /var/lib/kurnik-appliance/setup-done || fail "no setup-done"
  ! vm sudo test -e /var/lib/kurnik-appliance/code || fail "the setup code outlived setup"
  ! vm sudo test -e /etc/issue.d/50-kurnik-setup.issue || fail "the setup banner outlived setup"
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
    --nameserver 1.1.1.1 --ciuser kurnik --sshkeys /dev/stdin --serial0 socket" <"$WORK/id_ed25519.pub"
start=$SECONDS
pve "qm start $VMID"
# The serial console, for what the journal cannot show (the end of a shutdown).
# Test-only: --serial0 above is the one difference from the documented VM.
pve "command -v socat >/dev/null || apt-get install -y -qq socat >/dev/null
  nohup socat -u UNIX-CONNECT:/var/run/qemu-server/$VMID.serial0 OPEN:/root/serial-$VMID.log,creat,append \
    >/dev/null 2>&1 </dev/null &"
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
grep -q '^tags:.*kurnik-appliance' <<<"$(pve "qm config $VMID")" || fail "the appliance VM is not tagged"
! pve "pveum user list --output-format json" | jq -e 'map(.userid) | index("kurnik-setup@pve")' >/dev/null ||
  fail "the setup user is left, with Administrator on /"

step "The installed kurnik makes a tenant"
# ssh hands the remote shell one string: no shell syntax in these arguments.
vm sudo -H kubectl wait proxmoxenvironment/ci --for=condition=Ready --timeout=1m ||
  fail "environment ci is not Ready"
# tenant NAME NET: a Tenant on NET.0/25 (NET is three octets and a dot
# offset, e.g. 198.51.100 0), applied in the appliance, waited for.
tenant() {
  vm sudo -H kubectl apply -f - <<EOF
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: $1}
spec:
  environmentName: ci
  quota: {vcpus: 2, memoryGiB: 4, diskGiB: 20, clusters: 1}
  owners: ["group:$1-admins"]
  network:
    subnets:
    - cidr: 198.51.100.$2/25
      gateway: 198.51.100.$(($2 + 1))
      addresses: [198.51.100.$(($2 + 20))-198.51.100.$(($2 + 99))]
    snat: true
  storage: [ci-thin]
EOF
  vm sudo -H kubectl wait "tenant/$1" --for=condition=Ready --timeout=5m
}
tenant team-a 0

step "Upgrade: a new OS disk as docs/appliance.md says, the wizard in upgrade mode"
# The same image stands in for the new version: an older version recorded
# on the data disk makes it one.
platform() { vm "sudo -H kubectl get secrets -A --field-selector metadata.name=ci-platform-token -o 'jsonpath={.items[*].data}' | sha256sum"; }
platform_before="$(platform)"
env_before="$(vm sudo sha256sum /var/lib/kurnik-appliance/environment.yaml)"
vm "echo v0.0.1 | sudo tee /var/lib/kurnik-appliance/installed-version >/dev/null"
# Shut down as the Proxmox UI does (guest agent, else ACPI). If it hangs,
# show what the guest is still waiting for.
if ! pve "qm shutdown $VMID --timeout 300"; then
  # The guest is half down and unreachable: its serial console, then the
  # journal of the hung shutdown after a new boot.
  pve "tr -d '\\r' </root/serial-$VMID.log | grep -av '^\\s*\$' | tail -n 80" | tee "$LOG/a-shutdown-serial.txt" || true
  pve "qm stop $VMID; qm start $VMID" || true
  start=$SECONDS
  until vm true 2>/dev/null || ((SECONDS - start >= 300)); do sleep 5; done
  vm "sudo journalctl -b -1 --no-pager -o short-monotonic | tail -n 250" >"$LOG/a-shutdown.txt" 2>&1 || true
  cat "$LOG/a-shutdown.txt"
  fail "the appliance did not shut down in 300 s"
fi
pve "set -eu
  qm set $VMID --delete scsi0
  unused=\$(qm config $VMID | sed -n 's/^\\(unused[0-9]*\\):.*/\\1/p')
  [ -n \"\$unused\" ]
  qm disk unlink $VMID --idlist \"\$unused\" --force
  qm set $VMID --scsi0 ci-thin:0,import-from=local:import/kurnik-appliance.qcow2 --boot order=scsi0
  qm start $VMID"
start=$SECONDS
until vm sudo test -s /var/lib/kurnik-appliance/code 2>/dev/null; do
  ((SECONDS - start < 600)) || fail "no setup code in upgrade mode 600 s after start"
  sleep 5
done
# The shutdown stopped the kind node cleanly, with kurnik installed (#152).
# The last stop the log records is that shutdown's.
applog="$(vm sudo cat /var/lib/kurnik-appliance/appliance.log)"
laststop="$(grep -E 'kind: node (stopped|did not stop)' <<<"$applog" | tail -n 1)"
echo "appliance.log: $laststop"
if ! grep -q 'node stopped cleanly' <<<"$laststop"; then
  tail -n 20 <<<"$applog"
  # The node's console (its systemd's output, kept across restarts): how
  # its previous run ended.
  vm "sudo docker logs --timestamps kurnik-control-plane 2>&1 | grep -v '^\s*$' | tail -n 150" || true
  fail "the kind node was not stopped cleanly at shutdown"
fi
sign_in
st="$(api GET /api/state)"
jq -e --arg u "https://$PVE_IP:8006" '.upgrade == true and .installedVersion == "v0.0.1" and .endpoint == $u' <<<"$st" >/dev/null ||
  fail "not in upgrade mode: $st"
new_token setup2
connect setup2
run_init '{}' "$LOG/a-upgrade.log"
[ "$(vm sudo sha256sum /var/lib/kurnik-appliance/environment.yaml)" = "$env_before" ] ||
  fail "the upgrade changed environment.yaml"
finish setup2
[ "$(vm sudo cat /var/lib/kurnik-appliance/installed-version)" = "$(vm kurnik version | cut -d' ' -f2)" ] ||
  fail "the upgrade did not record the version"
[ "$(platform)" = "$platform_before" ] ||
  fail "the upgrade changed the platform token: the operator may hold the deleted setup token"
vm sudo -H kubectl wait proxmoxenvironment/ci --for=condition=Ready --timeout=2m
# The operator still works on Proxmox with its own token: a new tenant.
tenant team-b 128
vm sudo -H kubectl wait tenant/team-a --for=condition=Ready --timeout=1m

printf '\nAppliance end-to-end test passed.\n'
