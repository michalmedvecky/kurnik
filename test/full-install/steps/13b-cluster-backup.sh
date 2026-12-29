#!/usr/bin/env bash
# docs/cluster-backup.md on this default installation (bundled store): see the
# backups, open an archive by hand, restore the cluster.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
kubectl get etcdsnapshots -n tenant-team-a
msg() { kubectl get cluster web -n tenant-team-a -o jsonpath='{.status.conditions[?(@.type=="EtcdBackup")].reason}: {.status.conditions[?(@.type=="EtcdBackup")].message}{"\n"}'; }
m=$(msg); case $m in Stored:*) ok "EtcdBackup $m";; *) bad "EtcdBackup, expected Stored, got '$m'";; esac
first=$(kubectl get etcdsnapshots -n tenant-team-a --sort-by=.metadata.creationTimestamp -o name | head -n 1); first=${first##*/}
[ -n "$first" ] || skip "no snapshot of web"

# By hand, as the page says.
kubectl -n kurnik-monitoring port-forward svc/seaweedfs 8333 >"$LOGS/pf.log" 2>&1 &
pf=$!; sleep 5
export AWS_ACCESS_KEY_ID=kurnik-etcd AWS_DEFAULT_REGION=us-east-1
AWS_SECRET_ACCESS_KEY=$(kubectl -n kurnik-system get secret kurnik-etcd-store -o jsonpath='{.data.secretAccessKey}' | base64 -d); export AWS_SECRET_ACCESS_KEY
aws --version
aws --endpoint-url http://127.0.0.1:8333 s3 ls --recursive s3://kurnik-etcd/etcd/ | tee "$LOGS/s3ls.txt"
path=$(awk '/team-a_/ && /web_/ && /\.age$/ {print $4}' "$LOGS/s3ls.txt" | tail -n 1)
rm -rf hand && mkdir hand && cd hand
if aws --endpoint-url http://127.0.0.1:8333 s3 cp "s3://kurnik-etcd/$path" .; then ok "archive downloaded"; else bad "aws s3 cp"; fi
kill $pf
GOBIN=~/.local/bin logged age go install filippo.io/age/cmd/age@v1.4.0
echo "age $(age --version)"
uid=$(kubectl get tenant team-a -o jsonpath='{.metadata.uid}')
(umask 077; kubectl -n kurnik-system get secret "etcd-backup-key-$uid" -o jsonpath='{.data.identity}' | base64 -d > team-a.key)
mkdir web && age -d -i team-a.key *.tar.gz.age | tar -xz -C web
cat web/etcd/snapshot.db.* > snapshot.db
expect "snapshotSHA256 in the manifest" "$(jq -r .snapshotSHA256 web/manifest.json)" "$(sha256sum snapshot.db | cut -d' ' -f1)"
ls web/pki | paste -sd' '
cd .. && rm -rf hand

# A restore of the cluster's first snapshot, and then back again with the one
# kurnik takes before a restore. The app does not tell them apart: the first
# snapshot is some minutes younger than the cluster, and can hold it. So make
# something that is certainly younger.
K="kubectl --kubeconfig web.kubeconfig"
marker() { $K get configmap made-after-snapshot --ignore-not-found -o name; }
made() { $K create configmap made-after-snapshot; [ -n "$(marker)" ]; }
until_ok 60 made || skip "no ConfigMap in web"
vol=$($K get pvc hello -o jsonpath='{.spec.volumeName}')
restore() { # restore <snapshot>
  local t=$SECONDS rc
  echo web | timeout 40m kurnik cluster restore web --tenant team-a --snapshot "$1" > "$LOGS/restore-$1.log" 2>&1; rc=$?
  cut -c1-400 "$LOGS/restore-$1.log" | tail -n 40
  expect "exit code of kurnik cluster restore $1" 0 "$rc"
  echo "it took $(((SECONDS - t) / 60)) min"
  if kubectl -n tenant-team-a wait cluster/web --for=condition=Available --timeout=15m; then ok "cluster web Available after the restore"
  else bad "cluster web, expected Available within 15 minutes of the restore"; fi
}
restore "$first"
gone() { local o; o=$(marker 2>&1) && [ -z "$o" ]; }
if until_ok 120 gone; then ok "what was made after the snapshot is gone"; else bad "ConfigMap made after the snapshot, expected none, got '$(marker 2>&1 | tail -n 1)'"; fi
kubectl get etcdsnapshots -n tenant-team-a
back=$(kubectl get etcdsnapshots -n tenant-team-a --no-headers | awk '/before-restore/ {print $1}' | tail -n 1)
[ -n "$back" ] || skip "no snapshot with the reason before-restore"
restore "$back"
returned() { [ "$(marker 2>/dev/null)" = configmap/made-after-snapshot ]; }
if until_ok 120 returned; then ok "what was made after the first snapshot is back"; else bad "ConfigMap made after the first snapshot, expected it back, got '$(marker 2>&1 | tail -n 1)'"; fi
expect "volume of hello" "$vol" "$($K get pvc hello -o jsonpath='{.spec.volumeName}')"
answers() { curl -s -m 5 http://198.51.100.200/ | grep -q 'hello from kurnik'; }
if until_ok 600 answers; then ok "the app answers after $WAITED s: $(curl -s http://198.51.100.200/)"; else bad "the app does not answer"; $K get pods,svc -A | head -n 40; fi
kubectl -n tenant-team-a get machines
exit 0
