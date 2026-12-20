#!/usr/bin/env bash
# Gives the lab suite a service in another tenant (KURNIK_LAB_FOREIGN_ADDRESS):
# the tenant "ci-foreign" on 203.0.113.0/24 and, in its pool and network, a
# small VM behind the firewall kurnik writes for its nodes, that answers
# HTTP on 203.0.113.20. Run after pve-up.sh and kurnik init.
# Prints the address.
set -euo pipefail

WORK="${WORK:-/mnt/kurnik-ci}"
CONTEXT="${CONTEXT:-kind-kurnik}"
TEMPLATE_VMID="${TEMPLATE_VMID:-7001}"
VMID="${VMID:-7002}"
ADDRESS=203.0.113.20
PVE_IP=192.0.2.10

pve() { ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i "$WORK/id_ed25519" "root@$PVE_IP" "$@"; }
k() { kubectl --context "$CONTEXT" "$@"; }

k apply -f - >&2 <<EOF
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: ci-foreign}
spec:
  environmentName: ci
  quota: {vcpus: 1, memoryGiB: 1, diskGiB: 1, clusters: 1}
  owners: ["group:ci-foreign-owners"]
  network:
    subnets:
    - cidr: 203.0.113.0/24
      gateway: 203.0.113.1
      addresses: [203.0.113.20-203.0.113.99]
      loadBalancerAddresses: [203.0.113.200-203.0.113.219]
    snat: true
  storage: [ci-thin]
EOF
k wait tenant/ci-foreign --for=condition=Ready --timeout=5m >&2
pool="$(k get tenant ci-foreign -o jsonpath='{.status.proxmox.pool}')"
vnet="$(k get tenant ci-foreign -o jsonpath='{.status.proxmox.vnet}')"
for v in "$pool" "$vnet"; do
  [[ "$v" =~ ^[A-Za-z0-9_/-]+$ ]] || { echo "unexpected pool or vnet name: '$v'" >&2; exit 1; }
done

# The operator applies the SDN asynchronously; the vnet's bridge follows.
for _ in $(seq 36); do pve "ip link show $vnet" >/dev/null 2>&1 && break; sleep 5; done
if ! pve "ip link show $vnet" >/dev/null 2>&1; then
  echo "vnet $vnet has no bridge on the node. Tenant conditions, SDN, tasks:" >&2
  k get tenant ci-foreign -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}' >&2
  pve "pvesh get /cluster/sdn/vnets --pending 1 --output-format json; echo
    cat /etc/network/interfaces; ls /etc/network/interfaces.d
    pvesh get /cluster/tasks --output-format json | python3 -c 'import json,sys
for t in json.load(sys.stdin)[:8]: print(t.get(\"type\"), t.get(\"user\"), t.get(\"status\"))'
    journalctl -n 15 --no-pager -u pvedaemon" >&2
  k -n kurnik-system logs deploy/kurnik-controller-manager --tail=400 | grep -iE "sdn|vnet|error" | tail -15 >&2
  exit 1
fi

pve "set -eu
  cat > /var/lib/vz/snippets/ci-foreign.yaml <<'EOT'
#cloud-config
runcmd:
  # The node image starts kubelet, which restarts every few seconds without a
  # cluster and takes CPU the nodes under test need.
  - [systemctl, disable, --now, kubelet, containerd]
  - [sh, -c, 'mkdir -p /srv/www && echo ci-foreign > /srv/www/index.html']
  - [systemd-run, --unit, ci-foreign, python3, -m, http.server, '80', --directory, /srv/www]
EOT
  qm clone $TEMPLATE_VMID $VMID --name kurnik-ci-foreign --pool $pool
  qm set $VMID --memory 512 --cores 1 --net0 virtio,bridge=$vnet,firewall=1 --ide2 ci-thin:cloudinit \
    --ipconfig0 ip=$ADDRESS/24,gw=203.0.113.1 --nameserver 1.1.1.1 --cicustom user=local:snippets/ci-foreign.yaml
" >&2
# The firewall kurnik writes for its own node VMs, by kurnik's own code.
prefix="kurnik-$(k -n kurnik-system get configmap kurnik-installation -o jsonpath='{.data.id}')-"
go run ./test/nested/foreignfw -token-file "$WORK/token" -prefix "$prefix" -vmid "$VMID" -bridge "$vnet" \
  -own 203.0.113.0/24 -tenants 198.51.100.0/24,203.0.113.0/24 -hosts "$PVE_IP,198.51.100.1,203.0.113.1" >&2
pve "qm start $VMID" >&2

for _ in $(seq 90); do
  if curl -fs -m 3 "http://$ADDRESS/" | grep -q ci-foreign; then echo "$ADDRESS"; exit 0; fi
  sleep 10
done
echo "the foreign service at $ADDRESS does not answer" >&2
exit 1
