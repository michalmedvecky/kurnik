#!/bin/bash
# Written by kurnik: starts this cluster's control plane from a snapshot of
# its etcd. kubeadm runs after this script, whatever its result, and would
# start an empty cluster; so it does not end before etcd's data is in place.
root=${KURNIK_ROOT:-}
log=$root/var/log/kurnik-etcd-restore.log
if [ "${1:-}" != now ]; then
  # Only the node that begins the control plane; the others join it.
  config=$root/run/kubeadm/kubeadm.yaml
  if [ ! -f "$config" ]; then
    config=$root/etc/kubeadm.yml
    grep -qs '^kubeadm init' "$root/etc/kubeadm.sh" || exit 0
  fi
  echo "kurnik: restoring etcd from the snapshot @SNAPSHOT@; see $log"
  until bash -euo pipefail "$0" now "$config" >>"$log" 2>&1; do
    echo "kurnik: etcd is not restored yet, trying again; see $log: $(tail -n 1 "$log" | cut -c1-300)"
    sleep "${KURNIK_WAIT:-15}"
  done
  echo "kurnik: etcd is restored"
  exit 0
fi

export PATH=$PATH:/opt/bin
date -u
work=$root/var/lib/kurnik-etcd-restore
rm -rf "$work"
install -d -m 700 "$work"
cat >"$work/ca.crt" <<'PEM'
@CA@
PEM
curl --config - --cacert "$work/ca.crt" --output "$work/snapshot.enc" <<'CURL'
url = "@URL@"
header = "Authorization: Bearer @TOKEN@"
fail
silent
show-error
connect-timeout = 20
CURL
openssl enc -d -aes-256-ctr -K @KEY@ -iv @IV@ -in "$work/snapshot.enc" | gunzip >"$work/snapshot.db"
rm "$work/snapshot.enc"
echo "@SHA256@  $work/snapshot.db" | sha256sum --check

# With the etcd that this node will run.
image=$(kubeadm config images list --config "$2" | grep /etcd:)
ctr -n k8s.io images ls -q | grep -qxF "$image" || ctr -n k8s.io images pull "$image"
ip=$(ip -4 -o route get 192.0.2.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
name=$(hostname)
ctr -n k8s.io containers rm kurnik-etcd-restore 2>/dev/null || true
etcdutl() {
  ctr -n k8s.io run --rm --mount "type=bind,src=$work,dst=$work,options=rbind:rw" "$image" kurnik-etcd-restore etcdutl "$@"
}
# The revision jumps ahead of all that the cluster has had, so that no watcher
# takes old data for new or misses a change.
revision=$(etcdutl snapshot status "$work/snapshot.db" --write-out json | sed -n 's/.*"revision":\([0-9]*\).*/\1/p')
bump=$((@REVISION@ - revision))
[ "$bump" -gt 0 ]
# The checksum that etcd puts at the end is not kept in backups; the one above
# is of the same bytes.
etcdutl snapshot restore "$work/snapshot.db" --skip-hash-check --data-dir "$work/etcd" --name "$name" \
  --initial-cluster "$name=https://$ip:2380" --initial-advertise-peer-urls "https://$ip:2380" \
  --bump-revision "$bump" --mark-compacted
test -d "$work/etcd/member"
rm -rf "$root/var/lib/etcd"
mv "$work/etcd" "$root/var/lib/etcd"
chmod 700 "$root/var/lib/etcd"
rm -rf "$work"
