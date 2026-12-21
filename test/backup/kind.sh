#!/usr/bin/env bash
# Backup and restore of a kind management cluster (decision 0034), without
# Proxmox:
#
#   1. a kind cluster with a custom resource of group *.kurnik.run, a
#      Secret, a Deployment, a volume a non-root pod writes to and two service account tokens (a legacy Secret
#      token and a bound token from the TokenRequest API);
#   2. kurnik backup to a directory, encrypted with a fresh age key; an
#      archive is unreadable without the key;
#   3. the kind cluster is deleted, kurnik restore makes it again;
#   4. the objects are back with their UIDs, the Deployment runs in the new
#      node, and both tokens issued before the backup are still accepted
#      (same CA and service account key);
#   5. --keep 1 removes the older archive.
#
# Usage: test/backup/kind.sh   (needs docker, kind, kubectl, go)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
name=${KIND_CLUSTER:-kurnik-backup}
ctx=kind-$name
work=$(mktemp -d)
k() { kubectl --context "$ctx" "$@"; }
fail() { echo "FAIL  $*" >&2; exit 1; }
trap 'rm -rf "$work"' EXIT

kurnik=$work/kurnik
(cd "$root" && go build -o "$kurnik" ./cmd/kurnik)
GOBIN=$work go install filippo.io/age/cmd/age-keygen@v1.4.0
"$work/age-keygen" -pq -o "$work/key.txt" 2>/dev/null
recipient=$("$work/age-keygen" -y "$work/key.txt")

echo "== a cluster with objects to keep"
kind create cluster --name "$name" --wait 120s
k apply -f - <<'YAML'
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.test.kurnik.run
spec:
  group: test.kurnik.run
  scope: Namespaced
  names: {plural: widgets, singular: widget, kind: Widget}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        x-kubernetes-preserve-unknown-fields: true
YAML
k wait --for=condition=Established crd/widgets.test.kurnik.run --timeout=60s
k create namespace keep
k apply -n keep -f - <<'YAML'
apiVersion: test.kurnik.run/v1
kind: Widget
metadata:
  name: w1
spec:
  colour: green
---
apiVersion: v1
kind: Secret
metadata:
  name: token-like
stringData:
  token: kurnik-test-secret
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: reader
---
apiVersion: v1
kind: Secret
metadata:
  name: reader-token
  annotations:
    kubernetes.io/service-account.name: reader
type: kubernetes.io/service-account-token
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: widget-reader
rules:
- {apiGroups: [test.kurnik.run], resources: [widgets], verbs: [get, list]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: reader
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: widget-reader}
subjects:
- {kind: ServiceAccount, name: reader, namespace: keep}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
spec:
  replicas: 1
  selector: {matchLabels: {app: app}}
  template:
    metadata: {labels: {app: app}}
    spec:
      containers:
      - name: pause
        image: registry.k8s.io/pause:3.10
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: writer
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector: {matchLabels: {app: writer}}
  template:
    metadata: {labels: {app: writer}}
    spec:
      securityContext: {runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001}
      containers:
      - name: writer
        image: busybox:1.37
        command: ["sh", "-c", "echo ok > /data/x && exec sleep 100000"]
        volumeMounts: [{name: data, mountPath: /data}]
      volumes: [{name: data, persistentVolumeClaim: {claimName: data}}]
YAML
k -n keep rollout status deploy/app --timeout=120s
k -n keep rollout status deploy/writer --timeout=120s
for _ in $(seq 30); do
  legacy=$(k -n keep get secret reader-token -o jsonpath='{.data.token}' | base64 -d) && [[ -n $legacy ]] && break
  sleep 2
done
bound=$(k -n keep create token reader --duration=2h)
widget_uid=$(k -n keep get widget w1 -o jsonpath='{.metadata.uid}')
deploy_uid=$(k -n keep get deploy app -o jsonpath='{.metadata.uid}')
server=$(k config view --minify -o jsonpath='{.clusters[0].cluster.server}')
# --kubeconfig=/dev/null: no admin client certificate next to the token.
as_reader() {
  kubectl --kubeconfig=/dev/null --server "$server" --insecure-skip-tls-verify --token "$1" -n keep get widgets -o name
}
whoami_as() {
  kubectl --kubeconfig=/dev/null --server "$server" --insecure-skip-tls-verify --token "$1" auth whoami \
    -o jsonpath='{.status.userInfo.username}'
}
[[ $(as_reader "$legacy") == widget.test.kurnik.run/w1 ]] || fail "legacy token does not work before the backup"
[[ $(whoami_as "$legacy") == system:serviceaccount:keep:reader ]] || fail "the token is not the service account's"

echo "== kurnik backup"
"$kurnik" backup --kind-cluster "$name" --to "$work/backups" --recipient "$recipient"
archive=$(ls "$work/backups")
[[ $(ls "$work/backups" | wc -l) == 1 ]] || fail "expected one archive, got: $archive"
if grep -q kurnik-test-secret "$work/backups/$archive"; then fail "the archive is not encrypted"; fi
"$work/age-keygen" -pq -o "$work/other.txt" 2>/dev/null
if "$kurnik" restore --from "$work/backups/$archive" --identity "$work/other.txt" --yes 2>"$work/err"; then
  fail "restore with another key succeeded"
fi
grep -q "cannot decrypt" "$work/err" || fail "unexpected error with another key: $(cat "$work/err")"

echo "== restore refuses while the cluster exists"
if "$kurnik" restore --from "$work/backups/" --identity "$work/key.txt" --yes --pki-dir "$work/pki0" 2>"$work/err"; then
  fail "restore over an existing kind cluster succeeded"
fi
grep -q "exists already" "$work/err" || fail "unexpected error: $(cat "$work/err")"

echo "== the management cluster is lost"
kind delete cluster --name "$name"

echo "== kurnik restore"
"$kurnik" restore --from "$work/backups/" --identity "$work/key.txt" --yes --pki-dir "$work/pki"

echo "== checks"
[[ $(k -n keep get widget w1 -o jsonpath='{.metadata.uid}') == "$widget_uid" ]] || fail "Widget UID changed"
[[ $(k -n keep get widget w1 -o jsonpath='{.spec.colour}') == green ]] || fail "Widget spec lost"
[[ $(k -n keep get deploy app -o jsonpath='{.metadata.uid}') == "$deploy_uid" ]] || fail "Deployment UID changed"
[[ $(k -n keep get secret token-like -o jsonpath='{.data.token}' | base64 -d) == kurnik-test-secret ]] ||
  fail "Secret lost"
k -n keep rollout status deploy/app --timeout=120s
pod_ids=$(k -n keep get pods -l app=app -o jsonpath='{.items[*].status.containerStatuses[*].containerID}')
running=$(docker exec "$name-control-plane" crictl ps -q --no-trunc)
for id in $pod_ids; do grep -q "${id#containerd://}" <<<"$running" || fail "pod container $id does not run"; done
# The volume is there and writable for the pod's user (its data is not kept).
[[ $(k -n keep exec deploy/writer -- cat /data/x) == ok ]] || fail "the non-root pod cannot write to its volume"
server=$(k config view --minify -o jsonpath='{.clusters[0].cluster.server}')
[[ $(as_reader "$legacy") == widget.test.kurnik.run/w1 ]] || fail "legacy token issued before the backup is refused"
[[ $(as_reader "$bound") == widget.test.kurnik.run/w1 ]] || fail "bound token issued before the backup is refused"
[[ $(whoami_as "$bound") == system:serviceaccount:keep:reader ]] || fail "bound token is not the service account's"
echo "== a write after the restore is seen by a watch (revision bumped)"
k -n keep annotate widget w1 kurnik.run/after-restore=yes
k -n keep get widget w1 -o jsonpath='{.metadata.annotations.kurnik\.run/after-restore}' | grep -q yes ||
  fail "write after restore lost"
k -n keep scale deploy app --replicas=2
k -n keep rollout status deploy/app --timeout=120s

echo "== a second backup with --keep 1"
sleep 1
"$kurnik" backup --kind-cluster "$name" --to "$work/backups" --recipient "$recipient" --keep 1
[[ $(ls "$work/backups") != "$archive" && $(ls "$work/backups" | wc -l) == 1 ]] ||
  fail "--keep 1 left: $(ls "$work/backups")"

kind delete cluster --name "$name"
echo "PASS  backup and restore on kind"
