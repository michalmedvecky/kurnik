# Shared by the spikes: sourced, not run.
WORK="${WORK:-/mnt/kurnik-ci}"
RESULTS="$WORK/results.txt"
k() { kubectl --context kind-kurnik "$@"; }
pve() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i "$WORK/id_ed25519" root@192.0.2.10 "$@"; }
START=$SECONDS
note() { printf '[%4ds] %s\n' "$((SECONDS - START))" "$*" | tee -a "$RESULTS"; }
# shows a command's output in the results
show() { note "\$ $*"; "$@" 2>&1 | cut -c1-400 | sed 's/^/    /' | tee -a "$RESULTS"; }
# until_ok SECONDS WHAT COMMAND...: polls; the result says how long it took.
until_ok() {
  local limit=$1 what=$2 t0=$SECONDS; shift 2
  while ! "$@" >/dev/null 2>&1; do
    if [ $((SECONDS - t0)) -ge "$limit" ]; then note "FAIL  $what: not within ${limit}s"; return 1; fi
    sleep 5
  done
  note "ok    $what after $((SECONDS - t0))s"
}
tenant() { # name quota-json
  k apply -f - <<EOT
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: $1}
spec:
  environmentName: ci
  quota: $2
  owners: ["group:$1-owners"]
  network:
    subnets:
    - cidr: 198.51.100.0/24
      gateway: 198.51.100.1
      addresses: [198.51.100.20-198.51.100.99]
      loadBalancerAddresses: [198.51.100.200-198.51.100.219]
    snat: true
  storage: [ci-thin]
EOT
  k wait "tenant/$1" --for=condition=Ready --timeout=5m
}
