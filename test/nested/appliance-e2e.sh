#!/usr/bin/env bash
# End-to-end test of the appliance (issues #134, #148) on the throwaway
# Proxmox of pve-up.sh: downloads IMAGE into the Import storage through the
# Proxmox API (as Download from URL does), creates the appliance VM with the
# qm command of docs/appliance.md, drives the setup wizard's API as a
# browser would (setup code from the guest agent, certificate check, token,
# discovery, kurnik init, token deletion), imports the node template from
# this machine as a workstation, makes a tenant and a cluster of it in the
# installed kurnik (its nodes Ready, its metrics accepted by the appliance),
# then upgrades it as docs/appliance.md says: the image uploaded through the
# API, the OS disk replaced (by the same image, with an older version
# recorded on the data disk), the wizard in upgrade mode, the cluster still
# there and sending metrics, and a second tenant. Usage:
#
#   test/nested/appliance-e2e.sh IMAGE.qcow2 NODE-IMAGE.qcow2 KUBERNETES-VERSION
#
# Needs: pve-up.sh run before (WORK holds its key and token), curl, jq, ssh,
# python3, kurnik (for the node template).
set -euo pipefail
trap 'echo "appliance-e2e.sh: line $LINENO failed: $BASH_COMMAND" >&2' ERR

usage="usage: appliance-e2e.sh IMAGE.qcow2 NODE-IMAGE.qcow2 KUBERNETES-VERSION"
IMAGE="$(realpath "${1:?$usage}")"
NODE_IMAGE="$(realpath "${2:?$usage}")"
KUBE="${3:?$usage}"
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
# papi METHOD PATH [CURL-ARGS...]: the Proxmox API, as the administrator of
# pve-up.sh (whose browser the Proxmox UI would be).
papi() {
  local m="$1" p="$2"
  shift 2
  curl -fsSk --connect-timeout 10 --max-time 900 -X "$m" -H "Authorization: PVEAPIToken=$(cat "$WORK/token")" "https://$PVE_IP:8006/api2/json$p" "$@"
}
# wait_task UPID: waits for a Proxmox task to end and prints its exit status;
# the end of its log goes to $LOG/task.log. The task runs on the node that
# took the request: the UPID names it (S10).
wait_task() {
  local node path st
  [[ "$1" =~ ^UPID: ]] || { echo "no task: '$1'"; return; }
  node="$(cut -d: -f2 <<<"$1")"
  path="/nodes/$node/tasks/$(jq -rn --arg u "$1" '$u|@uri')"
  for _ in $(seq 180); do
    st="$(papi GET "$path/status")"
    if [ "$(jq -r .data.status <<<"$st")" = stopped ]; then
      jq -r .data.exitstatus <<<"$st"
      papi GET "$path/log?limit=100000" | jq -r '.data[].t' | grep -v '% ' | tail -n 20 >"$LOG/task.log"
      [ "$(jq -r .data.exitstatus <<<"$st")" = OK ] || cat "$LOG/task.log" >&2
      return
    fi
    sleep 5
  done
  fail "task $1 did not end in 15 minutes"
}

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

step "Download the image into the Import storage, as Download from URL does"
# This machine serves the image as the release page would.
python3 -m http.server 8099 --bind 192.0.2.1 --directory "$(dirname "$IMAGE")" >"$LOG/a-http.log" 2>&1 &
http=$!
trap 'kill $http 2>/dev/null || true' EXIT
src="http://192.0.2.1:8099/$(basename "$IMAGE")"
for _ in $(seq 30); do curl -fsI -o /dev/null "$src" && break; sleep 1; done
sum="$(sha256sum "$IMAGE" | cut -d' ' -f1)"
# download FILENAME CHECKSUM: the request of the UI's dialog; prints the UPID.
download() {
  papi POST /nodes/pve/storage/local/download-url --data-urlencode content=import --data-urlencode "filename=$1" \
    --data-urlencode "url=$src" --data-urlencode checksum-algorithm=sha256 --data-urlencode "checksum=$2" | jq -r .data
}
# A wrong checksum, as from another release, is refused for that reason,
# and no file is left.
[ "$(wait_task "$(download kurnik-wrong.qcow2 "$(printf '0%.0s' {1..64})")")" != OK ] ||
  fail "Proxmox took the image with a wrong checksum"
grep -qi 'checksum' "$LOG/task.log" || fail "the download failed, but not on the checksum"
! papi GET /nodes/pve/storage/local/content | jq -e '.data[] | select(.volid | endswith("kurnik-wrong.qcow2"))' >/dev/null ||
  fail "the image with a wrong checksum was kept"
[ "$(wait_task "$(download kurnik-appliance.qcow2 "$sum")")" = OK ] || fail "downloading the image failed"
kill $http

step "Create the appliance VM as docs/appliance.md does"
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
# No CA pasted, the fingerprint confirmed: the wizard reads the cluster's
# CA from Proxmox, and the installation verifies Proxmox with it.
px="$(connect setup1)"
echo "$px"
jq -e '.caFromProxmox == true and .insecure == false' <<<"$px" >/dev/null ||
  fail "the wizard did not take the cluster's CA: $px"

step "Discover and install"
d="$(api GET /api/discover)"
jq -c . <<<"$d"
jq -e '.nodes == ["pve"] and (.storages | map(.id) | index("ci-thin")) and (.zones | index("kurnik"))' <<<"$d" >/dev/null ||
  fail "discovery missed the node, the storage or the zone"
run_init "$(jq -nc --argjson r "$(jq .vmidRange <<<"$d")" '{name:"ci", nodes:["pve"], storage:["ci-thin"],
  zone:"kurnik", templatePool:"kurnik-images", dnsServers:["1.1.1.1"], vmidStart:$r.start, vmidEnd:$r.end,
  monitoringSeries:100000}')" "$LOG/a-init.log"
finish setup1
envfile="$(vm sudo cat /var/lib/kurnik-appliance/environment.yaml)"
if ! grep -q 'BEGIN CERTIFICATE' <<<"$envfile" || grep -q insecureSkipVerify <<<"$envfile"; then
  fail "the environment does not verify Proxmox with its CA: $envfile"
fi
grep -q '^tags:.*kurnik-appliance' <<<"$(pve "qm config $VMID")" || fail "the appliance VM is not tagged"
! pve "pveum user list --output-format json" | jq -e 'map(.userid) | index("kurnik-setup@pve")' >/dev/null ||
  fail "the setup user is left, with Administrator on /"

step "The installed kurnik makes a tenant"
# ssh hands the remote shell one string: no shell syntax in these arguments.
vm sudo -H kubectl wait proxmoxenvironment/ci --for=condition=Ready --timeout=1m ||
  fail "environment ci is not Ready"
# tenant NAME OFFSET QUOTA: a Tenant on 198.51.100.OFFSET/25, applied in
# the appliance, waited for.
tenant() {
  vm sudo -H kubectl apply -f - <<EOF
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: $1}
spec:
  environmentName: ci
  quota: $3
  owners: ["group:$1-admins"]
  network:
    subnets:
    - cidr: 198.51.100.$2/25
      gateway: 198.51.100.$(($2 + 1))
      addresses: [198.51.100.$(($2 + 20))-198.51.100.$(($2 + 99))]
      loadBalancerAddresses: [198.51.100.$(($2 + 100))-198.51.100.$(($2 + 119))]
    snat: true
  storage: [ci-thin]
EOF
  vm sudo -H kubectl wait "tenant/$1" --for=condition=Ready --timeout=5m
}
# Room for one cluster of two 3 GiB nodes, as in the lab suite.
tenant team-a 0 '{vcpus: 12, memoryGiB: 24, diskGiB: 210, clusters: 1}'

step "The node template, imported from this machine as docs/appliance.md says"
# With the appliance's environment and an administrator's token, at the
# VMID the wizard suggested for templates.
vm sudo cat /var/lib/kurnik-appliance/environment.yaml >"$WORK/appliance-environment.yaml"
kurnik image import --environment "$WORK/appliance-environment.yaml" --token-file "$WORK/token" \
  --file "$NODE_IMAGE" --kubernetes-version "$KUBE" --vmid "$(jq .templateVMID <<<"$d")" --import-storage local

step "A cluster of team-a, made by the appliance"
# The import loads this machine (compression, upload) and with it the
# appliance: its controllers can lose their leases and restart. Wait until
# they are back and their webhooks answer, as a person would retry.
vm sudo -H kubectl wait deploy -A --all --for=condition=Available --timeout=5m
# The lab suite's cluster with 3 GiB nodes, to fit next to the appliance.
cluster_yaml="$(cat <<EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: web, namespace: tenant-team-a}
spec:
  topology:
    classRef: {name: standard-v0.3.1, namespace: kurnik-system}
    version: $KUBE
    controlPlane: {replicas: 1}
    workers:
      machineDeployments:
      - {class: worker, name: pool-1, replicas: 1}
    variables:
    - {name: controlPlaneSize, value: {vcpus: 2, memoryGiB: 3, diskGiB: 40}}
    - {name: workerSize, value: {vcpus: 4, memoryGiB: 3, diskGiB: 60}}
EOF
)"
start=$SECONDS
until out="$(vm sudo -H kubectl apply -f - <<<"$cluster_yaml" 2>&1)"; do
  if ! grep -q 'failed calling webhook' <<<"$out" || ((SECONDS - start >= 300)); then
    fail "applying cluster web: $out"
  fi
  sleep 10
done
echo "$out"
# available: the Available condition of cluster web, and its message.
available() {
  vm sudo -H kubectl -n tenant-team-a get cluster web -o json |
    jq -r '.status.conditions[]? | select(.type == "Available") | "\(.status) \(.reason // "") \(.message // "")"'
}
start=$SECONDS
until [ "$(available | cut -d' ' -f1)" = True ]; do
  if ((SECONDS - start >= 1800)); then
    vm sudo -H kubectl get clusters,machines,proxmoxmachines -A -o wide || true
    fail "cluster web is not Available after 30 minutes: $(available)"
  fi
  sleep 20
done
echo "cluster web is Available $((SECONDS - start)) s after it was applied"
# The cluster's controllers in the appliance talk to Proxmox with the CA.
vm sudo -H kubectl -n tenant-team-a wait deploy/web-proxmox-ccm deploy/web-proxmox-csi \
  --for=condition=Available --timeout=5m
# wl ARGS...: kubectl against cluster web, in the appliance (which reaches
# the tenant network, as the management cluster must).
# Kept in the kurnik user's home, which is on the OS disk: fetched again
# after the upgrade.
wl_config() {
  vm "sudo -H kubectl -n tenant-team-a get secret web-kubeconfig -o jsonpath={.data.value} | base64 -d >web.kubeconfig"
}
wl_config
wl() { vm kubectl --kubeconfig web.kubeconfig "$@"; }
wl wait nodes --all --for=condition=Ready --timeout=10m
wl get nodes -o wide
# remote NAME: the cluster's agent's counter NAME for the appliance's
# gateway, as a whole number (empty when the agent does not answer).
remote() {
  wl -n kurnik-monitoring exec deploy/kurnik-metrics -c prometheus --request-timeout=30s -- \
    wget -T 20 -qO- http://localhost:9090/metrics 2>/dev/null |
    sed -n "s|^prometheus_remote_storage_$1{.*url=\"https://$ADDR:30443/api/v1/push\".*} \(.*\)|\1|p" |
    awk '{printf "%d\n", $1}' | head -n 1
}
# metrics_after T: waits until the agent sent a batch with samples after T,
# and checks that the gateway refused none. The sent timestamp also moves
# on a refusal (a 4xx is not retried), so the failed count is what shows
# that the gateway accepted them, as in the lab suite.
metrics_after() {
  local s f start=$SECONDS
  until s="$(remote queue_highest_sent_timestamp_seconds)"; [ "${s:-0}" -gt "$1" ]; do
    ((SECONDS - start < 600)) || fail "the cluster's agent sent nothing to $ADDR:30443 after $1 (last: ${s:-none})"
    sleep 15
  done
  f="$(remote samples_failed_total)"
  if [ "$f" != 0 ]; then # which answer, and what the gateway knew then
    wl -n kurnik-monitoring logs deploy/kurnik-metrics -c prometheus --tail=-1 2>&1 | grep -i 'non-recoverable' | tail -n 5 || true
    vm sudo -H kubectl -n kurnik-monitoring logs -l app.kubernetes.io/name=kurnik-monitoring-gateway --prefix --timestamps --tail=20 || true
    echo "The refusals, counted by their reason:"
    wl -n kurnik-monitoring logs deploy/kurnik-metrics -c prometheus --tail=-1 2>&1 |
      sed -n 's/.*non-recoverable.*returned HTTP status \(.*\)/\1/p' | sed 's/timestamp.*//' | cut -c1-280 | sort | uniq -c | tail -n 5 || true
  fi
  [ "$f" = 0 ] || fail "the appliance's gateway refused ${f:-an unknown number of} samples of cluster web"
  echo "the appliance took the cluster's metrics, the last batch sent at $s, none refused"
}
metrics_after 0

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
# The new image, uploaded to the Import storage as the UI's Upload does.
upid="$(papi POST /nodes/pve/storage/local/upload -F content=import -F checksum-algorithm=sha256 -F "checksum=$sum" \
  -F "filename=@$IMAGE;filename=kurnik-appliance-new.qcow2" | jq -r .data)"
[ "$(wait_task "$upid")" = OK ] || fail "uploading the image failed"
pve "set -eu
  qm set $VMID --delete scsi0
  unused=\$(qm config $VMID | sed -n 's/^\\(unused[0-9]*\\):.*/\\1/p')
  [ -n \"\$unused\" ]
  qm disk unlink $VMID --idlist \"\$unused\" --force
  qm set $VMID --scsi0 ci-thin:0,import-from=local:import/kurnik-appliance-new.qcow2 --boot order=scsi0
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
tenant team-b 128 '{vcpus: 2, memoryGiB: 4, diskGiB: 20, clusters: 1}'
vm sudo -H kubectl wait tenant/team-a --for=condition=Ready --timeout=1m
# The cluster outlived the upgrade, and the new appliance takes its metrics.
[ "$(available | cut -d' ' -f1)" = True ] || fail "cluster web is not Available after the upgrade: $(available)"
wl_config
wl wait nodes --all --for=condition=Ready --timeout=2m
metrics_after "$(date +%s)"

printf '\nAppliance end-to-end test passed.\n'
