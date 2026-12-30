# Install kurnik, step by step

This page takes you, or an AI agent, from an empty Proxmox VE cluster to a
working kurnik installation: two tenants, a cluster in each, an app with a
volume and a load balancer address, managed monitoring, the web console,
and a proof that the tenants are isolated. Every step says what to do,
how to check it worked, and where to look when it did not. You need no
knowledge of kurnik's code.

The [quick start](poc-quickstart.md) is the reference behind this page: it
explains each feature in depth (OIDC sign-in, volumes, firewall rules,
quota rules, token rotation). This page links to it instead of repeating
it. [Troubleshooting](troubleshooting.md) lists known failures and their
fixes.

This page installs `v0.1.0`, the first release. Its management cluster runs in
kind on one Linux machine, the **management host**. Read what this version
[does not do, or nobody has tested](compatibility.md#what-this-version-does-not-do-or-nobody-has-tested)
before you rely on it.

## How to read this page

- Commands run on the management host as an ordinary user with Docker
  rights, in one working directory (here `~/kurnik-install`), unless a step
  says otherwise. Steps marked **Proxmox** are done in the Proxmox web UI
  or with the API by a Proxmox administrator.
- Values in examples come from documentation ranges (`192.0.2.0/24`,
  `198.51.100.0/24`, `203.0.113.0/24`, `example.com`). Replace them with
  the values from step 0; never copy them as they are.
- A step marked **Destructive** deletes something. Do it only when you are
  sure the object is yours; an agent asks its operator first.
- Each step ends with a **Check**. Do not go on until it passes.

## 0. Collect the inputs

Fill in this table before you start (`mkdir -p ~/kurnik-install`, and keep
it there, for example as `inputs.md`). Ask the Proxmox administrator for
anything you do not know; do not guess. The example column is what the rest
of this page uses.

| Input | Example | Notes |
| --- | --- | --- |
| Proxmox API URL | `https://pve1.example.com:8006` | One member of the cluster. |
| Proxmox node(s) kurnik may use | `pve1` | See step 1 on SDN zones before listing more than one. |
| CA of the API certificate | `pve-root-ca.pem` | Unless you gave Proxmox a certificate of your own: `/etc/pve/pve-root-ca.pem` of any node, or in the web UI the node's System, Certificates, `pve-root-ca.pem`, View Certificate. Save it as `~/kurnik-install/pve-root-ca.pem`. |
| Administrator API token | `kurnik-bootstrap@pve!install` | `Administrator` on `/`, privilege separation off. Kept in a file, never printed. |
| VMID block for kurnik | `7000-7999` | Free and reserved for kurnik. Templates take the start, clusters the rest. |
| Template VMID | `7001` | Inside the block, outside `vmidRange` below. |
| `vmidRange` for clusters | `7100-7999` | Each tenant takes 100 VMIDs of it (`vmidsPerTenant`). |
| SDN zone | `kurnik` | Type Simple. kurnik creates one vnet per tenant in it. |
| Storage for disks | `shared` | Content `images`. Any storage will do on one node; a shared one if you use several. |
| Storage with content Import | `local` | On the node, for `kurnik image import`'s upload. |
| DNS servers for nodes | `192.0.2.53` | Reachable from the tenant networks (see step 1). |
| Management host address | `192.0.2.10` | The address at which tenant networks reach this machine; for managed monitoring. |
| Address of the Proxmox node on the host's network | `192.0.2.11` | Tenant subnets are routed through it (step 3). |
| Tenant A subnet | `198.51.100.0/24`, gateway `.1` | Node addresses `.20-.99`, load balancer addresses `.200-.219`. Must not overlap any network in use. |
| Tenant B subnet | `203.0.113.0/24`, gateway `.1` | Same layout. |
| Environment name | `lab` | Your name for this Proxmox cluster in kurnik (step 5). |
| Owner groups | `team-a-admins`, `team-b-admins` | Group names of your identity provider, or any names for a test. |

**Capacity.** The two clusters of this page are five VMs with 16 vCPUs, 32
GiB of memory and 260 GiB of disk at the default sizes. The Proxmox
provider does not place a VM on a node whose memory is already promised to
other VMs and containers (counted by their configured size, running or not;
templates do not count), so check that the node has that much left; step 1
has the commands. A rolling update needs one more machine for a while, up
to 8 GiB. If the node has less, make the machines smaller, see
[machine sizes](#machine-sizes).

Kubernetes version: this page builds `v1.36.7`, which the current class
`standard-v0.9.0` offers.

The [appliance](appliance.md) is another way in: a VM image with a web
wizard instead of a management host. This page is the manual path, which
the appliance runs for you.

## 1. Prepare Proxmox

**Proxmox.** These are changes to the Proxmox cluster, made once by its
administrator. Turning the datacenter firewall on changes how every VM and
node is filtered: an agent asks before doing it.

1. **Version.** Proxmox VE 9.2 or later on every node, with
   `libpve-access-control` 9.2.3 or later (`pveversion -v` on each node)
   for the narrow platform token that `kurnik init` makes.
2. **API token.** A user (for example `kurnik-bootstrap@pve`) with the role
   `Administrator` on `/`, and an API token of it with privilege separation
   off. Save it on the management host in a file readable only by you, one
   line `user@realm!tokenname=secret`. Type the secret at the prompt, so it
   stays out of the shell history; an agent lets the person do this step
   and never sees the secret:

   ```shell
   mkdir -p ~/kurnik-install && cd ~/kurnik-install
   ( umask 077; read -rsp 'token secret: ' s; echo
     printf '%s\n' 'kurnik-bootstrap@pve!install='"$s" > token )
   ```

   `kurnik init` uses this token to create what kurnik needs, including a
   platform user with narrow rights whose token the operator gets. The
   administrator token itself is not stored in the installation; keep the
   file for `kurnik image import` and `kurnik uninstall --all`.
3. **Datacenter firewall on** (Datacenter, Firewall, Options, Firewall:
   Yes). kurnik isolates tenants with VM firewall rules, which Proxmox
   applies only while it is on. Check the input policy first: a `DROP`
   policy then also applies to the Proxmox nodes themselves, so make sure
   the rules let you (SSH, port 8006) and the cluster traffic in before you
   turn it on.
4. **SDN zone** of type Simple (Datacenter, SDN, Zones, Add, Simple, ID
   `kurnik`, IPAM `pve`), then Datacenter, SDN, Apply. kurnik is tested
   with a Simple zone on **one node**: the vnets of a Simple zone are local
   to each node, so VMs of one tenant on two nodes would not reach each
   other. Give kurnik one node unless your administrator provides a zone
   that spans nodes.
5. **Storage** for disks with content `Disk image`, and a storage on the
   node with content `Import` (Datacenter, Storage, Edit, Content). `local`
   with `Import` added is enough.
6. **IP forwarding** on the node (`sysctl net.ipv4.ip_forward` prints 1):
   the node routes between the tenant subnets, the host network and the
   internet.
7. **Host services for tenants.** Tenant VMs may not reach the Proxmox
   hosts at all by default. If the DNS server from step 0 is a Proxmox
   host, you will open UDP and TCP 53 with `hostAccess` (step 5).

**Check**, from the management host, with the token (it needs `curl` and
`jq`, see step 2). This helper reads the token from the file, so it appears
in no command line; later steps use it too. It checks the API against the CA
from step 0, saved as `~/kurnik-install/pve-root-ca.pem` (without
`--cacert` when a public authority issued the certificate):

```shell
cd ~/kurnik-install
cat > pve.sh <<'EOF'
PVE=https://pve1.example.com:8006
pve() {
  curl -fsS --cacert ~/kurnik-install/pve-root-ca.pem -K <(printf 'header = "Authorization: PVEAPIToken=%s"\n' "$(cat ~/kurnik-install/token)") \
    "$PVE/api2/json/$1"
}
EOF
. ./pve.sh            # again in every new shell
pve version | jq -r .data.version                       # 9.2 or later
pve nodes/pve1/apt/versions | jq -r '.data[] | select(.Package == "libpve-access-control") | .OldVersion'   # 9.2.3 or later (installed)
pve cluster/firewall/options | jq '.data | {enable, policy_in}'   # enable 1; policy_in as agreed, null means DROP
pve 'cluster/sdn/zones?running=1' | jq -r '.data[] | select(.zone == "kurnik") | .type'   # simple (applied)
pve storage/shared | jq -r .data.content                # contains images
pve nodes/pve1/storage | jq -r '.data[] | select(.content | test("import")) | .storage'   # lists local
pve nodes/pve1/status | jq '.data.memory.total / 1073741824 | floor'                       # GiB of memory of the node in total
pve 'cluster/resources?type=vm' |                       # GiB already promised; the total minus this holds step 0's 32
  jq '[.data[] | select(.node == "pve1" and .template != 1) | .maxmem] | (add // 0) / 1073741824 | ceil'
pve access/permissions | jq '.data["/"]["Permissions.Modify"]'                            # 1
pve 'cluster/resources?type=vm' | jq '[.data[] | select(.vmid >= 7000 and .vmid <= 7999) | .vmid]'   # [] on a fresh block
```

The API does not show IP forwarding (item 6); check it on the node
(`ssh root@<node> sysctl net.ipv4.ip_forward`) or confirm it with the
administrator.

## 2. Prepare the management host

A Linux machine (amd64) on the Proxmox network, for example a VM on the
cluster. Rough guide: 4 vCPUs, 8 GiB of memory (managed monitoring alone
requests about 2 GiB at its default size), 60 GiB of free disk.

Install:

- Docker, rootful, with buildx ([Docker's own
  packages](https://docs.docker.com/engine/install/) have it), and your user
  in the group `docker`;
- [kind](https://kind.sigs.k8s.io) v0.33 or later,
  [clusterctl](https://cluster-api.sigs.k8s.io) v1.15 (any v1.15.x),
  and `kubectl` 1.36 or 1.37;
- `git`, `make`, `curl`, `jq`, and `qemu-img`;
- [Go](https://go.dev/doc/install) 1.26.12 or later, only if you
  [build kurnik from source](#build-from-source) in step 4.

On Ubuntu 24.04, what is not Docker or Go comes from:

```shell
sudo apt-get update && sudo apt-get install -y git make curl jq qemu-utils
curl -fsSLo /tmp/kind https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64
curl -fsSLo /tmp/clusterctl https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.15.0/clusterctl-linux-amd64
curl -fsSLo /tmp/kubectl https://dl.k8s.io/release/v1.36.7/bin/linux/amd64/kubectl
sudo install /tmp/kind /tmp/clusterctl /tmp/kubectl /usr/local/bin/
```

Step 4 puts the CLI in `~/.local/bin`. Put that directory on the
`PATH` of every shell you use (a script does not read `~/.bashrc`: set it
there too, and Go's `/usr/local/go/bin` if you installed Go that way):

```shell
mkdir -p ~/.local/bin
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc && . ~/.bashrc
```

The machine that builds the node image (step 6), this one or another, needs
KVM and more packages. A new group counts only after a new login:

```shell
sudo apt-get update && sudo apt-get install -y git make curl jq unzip qemu-system-x86 qemu-utils xorriso python3-venv
sudo usermod -aG kvm "$USER"      # then log out and in, or run step 6's build with: sg kvm -c '...'
```

A kind cluster with many pods runs out of inotify instances. Raise the
limits, also across reboots; this keeps a value that is already higher:

```shell
for kv in max_user_instances=512 max_user_watches=524288; do
  k=fs.inotify.${kv%=*}; want=${kv#*=}; now=$(sysctl -n "$k")
  echo "$k = $(( now > want ? now : want ))"
done | sudo tee /etc/sysctl.d/90-kurnik.conf && sudo sysctl --system
```

**Check:**

```shell
docker info --format '{{.ServerVersion}}'        # answers without sudo
kind version; clusterctl version; kubectl version --client; jq --version
sysctl fs.inotify.max_user_instances             # 512 or more
kind get clusters                                 # no "kurnik"
ss -ltn 'sport = :30443 or sport = :30444' | tail -n +2   # empty: the monitoring and console ports are free
docker ps -q --filter publish=30443 --filter publish=30444   # empty too
docker buildx version; go version                 # versions; only to build from source
```

If `kind get clusters` lists `kurnik`, or something holds port 30443 or 30444, an
earlier installation or a leftover container is there: see
[Troubleshooting](troubleshooting.md#kind-cannot-start-port-30443-is-already-allocated).
Do not delete it without knowing whose it is.

## 3. Route the tenant subnets

The management cluster talks to each workload cluster's API server, and you
reach load balancer addresses, on the tenant subnets. Those exist only
behind the Proxmox node, so route them through it:

```shell
sudo ip route replace 198.51.100.0/24 via 192.0.2.11
sudo ip route replace 203.0.113.0/24 via 192.0.2.11
```

These are gone after a reboot. To make them permanent, put the route on
your network's router instead, or add it to the host's network
configuration (on Ubuntu Server, `routes:` of the interface in netplan). If
neither suits, a systemd unit adds them at every boot. It is the weakest of
the three: on Ubuntu Server an unattended system upgrade can restart
`systemd-networkd`, which then drops the routes, and kurnik loses its
clusters until you run `sudo systemctl restart kurnik-routes`:

```shell
sudo tee /etc/systemd/system/kurnik-routes.service >/dev/null <<'EOF'
[Unit]
Description=Routes to the kurnik tenant subnets
Wants=network-online.target
After=network-online.target
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/ip route replace 198.51.100.0/24 via 192.0.2.11
ExecStart=/usr/sbin/ip route replace 203.0.113.0/24 via 192.0.2.11
[Install]
WantedBy=multi-user.target
EOF
sudo systemctl daemon-reload && sudo systemctl enable --now kurnik-routes.service
```

The other direction matters too: with `--monitoring-address` (step 7),
tenant nodes send metrics to this host on TCP port 30443, from the Proxmox
node's address when the tenant has `snat: true`. Let that port through any
firewall on this host (Docker publishes the port, and such ports usually
bypass ufw's rules).

**Check:** `ip route get 198.51.100.20` names `via 192.0.2.11`. The
gateway answers only once the tenant exists (step 8).

## 4. Get kurnik

Download the CLI of the [release](https://github.com/michalmedvecky/kurnik/releases),
check it, and get the repository at the same version; step 6 uses a script
of it, step 11 an example:

```shell
V=v0.1.0
url=https://github.com/michalmedvecky/kurnik/releases/download/$V
mkdir -p ~/kurnik-install/$V && cd ~/kurnik-install/$V
curl -fsSL -O $url/kurnik-linux-amd64 -O $url/SHA256SUMS -O $url/SHA256SUMS.sigstore.json
sha256sum --check --ignore-missing SHA256SUMS &&
  install -D -m 0755 kurnik-linux-amd64 ~/.local/bin/kurnik
git clone --branch $V https://github.com/michalmedvecky/kurnik ~/src/kurnik
```

The checksum finds a damaged download. To check also that the files come
from kurnik's release workflow, use [cosign](https://github.com/sigstore/cosign/releases) 3:

```shell
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity https://github.com/michalmedvecky/kurnik/.github/workflows/release.yml@refs/tags/$V \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS
```

This CLI installs the images of its own release from `ghcr.io`; there is
nothing to build.

**Check:**

```shell
command -v kurnik      # ~/.local/bin/kurnik, and that directory is on PATH
kurnik version         # kurnik v0.1.0
for i in operator capmox console; do docker pull -q ghcr.io/michalmedvecky/kurnik-$i:v0.1.0; done      # three names, no "denied"
```

### Build from source

Instead of the download, to run a version that is not released. Build the
CLI and three images:

```shell
git clone https://github.com/michalmedvecky/kurnik ~/src/kurnik && cd ~/src/kurnik
go build -o ~/.local/bin/kurnik ./cmd/kurnik
make docker-build IMG=kurnik-operator:dev
docker build -t kurnik-console:dev console/
git clone --branch v0.9.2 https://github.com/ionos-cloud/cluster-api-provider-proxmox ~/src/capmox
git -C ~/src/capmox apply ~/src/kurnik/patches/capmox-v0.9.2/*.patch
docker build -t capmox:v0.9.2-kurnik.4 ~/src/capmox
```

The last three lines build the Proxmox provider with the patches kurnik
carries ([PATCHES.md](../PATCHES.md)); without them clusters on newer
Proxmox VE can get the same VMID, and tenant isolation does not work. If
`~/src/capmox` exists already, clone into a new directory and use it in the
next two commands too: `git apply` fails on a tree that is already
patched.

**Always rebuild the CLI after `git pull`.** An old `kurnik` binary on the
`PATH` runs the old installer: it misses options this page uses.

**Check:**

```shell
command -v kurnik                     # ~/.local/bin/kurnik, and that directory is on PATH
kurnik uninstall -h 2>&1 | grep -c -- '-all'      # 1 or more: the CLI is current
kurnik console -h >/dev/null 2>&1 && echo ok      # ok
docker image inspect --format '{{.Id}}' kurnik-operator:dev kurnik-console:dev capmox:v0.9.2-kurnik.4
```

The last command prints three IDs. Check images this way, not by
`grep` on `docker images`: Docker versions print names differently.

## 5. Describe the environment

`environment.yaml` tells kurnik about the Proxmox cluster:

```yaml
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: lab
spec:
  endpoint:
    urls: [https://pve1.example.com:8006]
    caBundle: |                     # the CA of the API's certificate
      -----BEGIN CERTIFICATE-----
      ...
      -----END CERTIFICATE-----
  nodes: [pve1]
  templatePool: kurnik-images
  storage: [shared]
  network:
    zone: kurnik
    dnsServers: [192.0.2.53]
  vmidRange: { start: 7100, end: 7999 }
```

| Field | Meaning |
| --- | --- |
| `metadata.name` | The environment's name; tenants refer to it in `environmentName`. |
| `endpoint.urls` | Proxmox API URLs of one cluster. |
| `endpoint.caBundle` | CA of the API's certificate, from step 0. Leave it out only when a public authority issued the certificate. The URL must be a name or address in the certificate: for Proxmox's own, the node's name or IP address. |
| `endpoint.insecureSkipVerify` | `true` turns the check off when `caBundle` is not set. Test systems only: whoever controls the network to Proxmox can then take kurnik's tokens. |
| `nodes` | Nodes kurnik may place VMs on; empty means all. |
| `templatePool` | Pool that holds the node templates; `kurnik image import` creates it. |
| `storage` | Storages tenants may be given. The first one gets the templates. |
| `network.zone` | The SDN zone from step 1. |
| `network.dnsServers` | DNS servers nodes get unless the tenant sets its own. |
| `network.reservedCIDRs` | Optional: networks no tenant subnet may overlap. |
| `vmidRange` | VMIDs for tenants, cut into blocks of `vmidsPerTenant` (default 100). Keep templates outside it. |
| `hostAccess` | Optional: traffic tenant VMs may send to the Proxmox hosts, for example `[{protocol: udp, ports: [53]}, {protocol: tcp, ports: [53]}]` when a host is the DNS server. |
| `bootstrapStorageRoot` | Optional: directory on every node for the bootstrap storages (default `/var/lib/vz/kurnik`). |

The `credentialsRef` field is filled in by `kurnik init`; leave it out.

There is nothing to check yet: step 6 uses the file first, and step 7 says
what is wrong with it.

## 6. Make the node template

kurnik clones every node from a template per Kubernetes version: Ubuntu
24.04 built with [image-builder](https://github.com/kubernetes-sigs/image-builder),
with `qemu-guest-agent`. Build it on a machine with KVM (about 30 minutes);
the repository's script does what the quick start describes. `BUILD` must
be a new, empty directory for each run:

```shell
cd ~/src/kurnik
mkdir -p ~/kurnik-image
KUBERNETES_VERSION=v1.36.7 BUILD=$HOME/kurnik-image/build-$(date +%s) \
  test/nested/node-image.sh ~/kurnik-image/node-v1.36.7.qcow2
```

Another machine than the management host needs the repository for this
(the `git clone` of step 4) and the packages of step 2; copy the `.qcow2`
to the same path on the management host afterwards.

Then, on the management host, import the image as a template with the
administrator token:

```shell
cd ~/kurnik-install
kurnik image import --environment environment.yaml --token-file token \
  --file ~/kurnik-image/node-v1.36.7.qcow2 --kubernetes-version v1.36.7 \
  --vmid 7001 --import-storage local
```

It uploads the image, creates the template `kurnik-ubuntu-2404-kube-v1.36.7`
in the environment's template pool on its first storage, tags it
`kurnik-node-image` and `kube-v1.36.7`, turns its firewall on with inbound
traffic dropped, and deletes the upload. It refuses a VMID that is in use or
inside `vmidRange`, and a second template for the same version: if the pool has
one from an earlier installation, skip the build and the import and use it.

**Check**, with the `pve` helper from step 1 (`. ~/kurnik-install/pve.sh`):

```shell
pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid == 7001) |
  "\(.name) template=\(.template) \(.tags | split(";") | (index("kurnik-node-image") != null) and (index("kube-v1.36.7") != null))"'
# kurnik-ubuntu-2404-kube-v1.36.7 template=1 true
```

Proxmox refreshes this list every few seconds: right after the import it
can still show `VM 7001 template=0`. Repeat it for up to a minute.

For nodes on Flatcar instead of Ubuntu, see [Flatcar nodes](flatcar.md); the
rest of this page stays the same.

If it stopped after creating the VM, it says so: delete that VM in Proxmox
(**Destructive**, VMID 7001 only) and run the import again.

## 7. Install the management cluster

```shell
cd ~/kurnik-install
kurnik init --environment environment.yaml --token-file token \
  --monitoring-address 192.0.2.10
```

If you built kurnik from source, name your images too:

```shell
kurnik init --environment environment.yaml --token-file token \
  --operator-image kurnik-operator:dev \
  --capmox-image capmox:v0.9.2-kurnik.4 --load-images \
  --monitoring-address 192.0.2.10
```

It takes 2 to 10 minutes and ends with
`kurnik is installed (installation <ID>). Next: ...`. `<ID>` is five
characters of `a-z` and `0-9`; the pools, users, roles, groups and storages
kurnik makes on Proxmox are named `kurnik-<ID>...` (node VMs are named after
their machines, tenant vnets get short generated names). Along the way it
prints that it made the platform user `kurnik-<ID>-platform@pve` and that
the token from `--token-file` is not kept. Running it again is safe: it
keeps the installation ID and what exists.

| Option | Use |
| --- | --- |
| `--environment`, `--token-file` | Required: the files from steps 5 and 1. |
| `--operator-image`, `--capmox-image`, `--load-images` | Images you built from source, copied from Docker into kind. Without them, the images of the CLI's own release. |
| `--monitoring-address host[:port]` | Where tenant networks reach the monitoring gateway: this host's address from step 0 (port 30443, which kind publishes). Without it, clusters get no managed monitoring until you run `kurnik init` (or `kurnik monitoring`) again with it. |
| `--monitoring=false` | No managed monitoring at all. |
| `--monitoring-series N` | Size Mimir for N active series of all tenants (default 200000). See [sizing](monitoring-sizing.md). |
| `--monitoring-storage-size 50Gi` | Size of the bundled object store (default 20Gi). |
| `--monitoring-s3-endpoint`, `--monitoring-s3-bucket`, `--monitoring-s3-credentials-file`, `--monitoring-s3-region`, `--monitoring-s3-ca-file`, `--monitoring-s3-insecure` | Your own S3 store instead of the bundled one; the CA file is for a certificate that no public CA signed ([quick start](poc-quickstart.md#managed-monitoring)). [Backups of the tenants' clusters](cluster-backup.md) go there too, also with `--monitoring=false`. |
| `--alert-smtp-host`, `--alert-smtp-from`, `--alert-smtp-user`, `--alert-smtp-password-file`, `--alert-smtp-insecure`, `--alert-webhook-allow` | The mail server that sends tenants' alerts, and private networks their webhooks may reach ([alerts](alerts.md#for-the-administrator)). |
| `--backup-recipients-file FILE` | Public age keys whose owners can open those backups when this installation is gone. |
| `--oidc-issuer-url`, `--oidc-client-id`, ... | Let tenant owners sign in to their clusters with your identity provider ([quick start](poc-quickstart.md#install)). |
| `--console-url`, `--console-admin-group`, ... | A web console on port 30444 of this host, where people sign in with that provider ([web console](console.md)). |
| `--bootstrap-storages N` | Bootstrap storages to make, one per tenant (default 16). |
| `--new-platform-token` | Replace the platform user's token, for example after a leak. |
| `--all-class-releases` | Put back the class releases that [`kurnik class prune`](class-moves.md#for-the-administrator-remove-old-releases) removed. |
| `--kind-cluster NAME` | Name of the kind cluster (default `kurnik`). |

**Check:**

```shell
kubectl config current-context                    # kind-kurnik
kubectl get proxmoxenvironment,clusterclass -A
kubectl get proxmoxenvironment lab -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}{"\n"}'
kubectl -n kurnik-system get configmap kurnik-installation -o jsonpath='{.data.id}{"\n"}'
kubectl get pods -A --no-headers | awk '$4 != "Completed" { split($3, r, "/"); if ($4 != "Running" || r[1] != r[2]) print }'   # nothing
```

The environment shows `READY True` and the Proxmox version; its conditions
include `FirewallOn=True` and `PackagesSupported=True`. The classes
`standard-v0.1.0` to `standard-v0.9.0` are listed; use
the newest. If the last command still prints pods, repeat it until it prints
nothing; on a slow machine that can take up to 10 minutes. Warning events
from the first minutes (probes of the API server, etcd or Mimir failing, a
controller in `BackOff`) are startup noise while everything starts at once;
only new ones matter.

## 8. Create the first tenant

A tenant is a team with its own Proxmox pool, users and tokens, VMIDs,
network and quota. `tenant-a.yaml`:

```yaml
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata:
  name: team-a
spec:
  environmentName: lab
  quota: { vcpus: 24, memoryGiB: 48, diskGiB: 400, clusters: 2 }
  network:
    subnets:
    - cidr: 198.51.100.0/24
      gateway: 198.51.100.1
      addresses: [198.51.100.20-198.51.100.99]
      loadBalancerAddresses: [198.51.100.200-198.51.100.219]
    snat: true
  storage: [shared]
  owners: [group:team-a-admins]
```

| Field | Meaning |
| --- | --- |
| `environmentName` | The environment from step 5. |
| `quota.vcpus`, `memoryGiB`, `diskGiB` | What the tenant's clusters may reserve together, see [the quota](#the-quota) below. Volumes count against `diskGiB` too. |
| `quota.clusters` | How many clusters the tenant may have. |
| `quota.metrics` | Managed monitoring limits; default `{activeSeries: 100000, samplesPerSecond: 20000, retentionDays: 30}`. `activeSeries: 0` turns it off for the tenant. |
| `quota.etcdBackups` | Room for the [backups of the tenant's clusters](cluster-backup.md), which kurnik takes by itself; default `{storageGiB: 10}`; `storageGiB: 0` turns them off. |
| `network.subnets` | One IPv4 subnet in this release. `addresses` are for nodes and API servers, `loadBalancerAddresses` for `LoadBalancer` services. Both inside `cidr` and not overlapping. |
| `network.snat` | Nodes reach the internet through the Proxmox node. Needed unless your network routes the subnet: nodes pull images at boot. |
| `network.dnsServers` | Optional: the tenant's own DNS servers instead of the environment's. |
| `network.existingVnet` | Optional: a vnet the Proxmox administrator made, instead of a new one ([quick start](poc-quickstart.md#a-tenant-and-a-cluster)). |
| `storage` | Storages of the environment the tenant may use. |
| `owners` | `group:<name>` or `user:<name>`: who may read the tenant, manage its clusters and read its metrics. |
| `oidcClientID` | Optional: the tenant's own client ID at your identity provider ([quick start](poc-quickstart.md#one-client-id-per-tenant)). |
| `tokenMaxAgeDays` | Optional: age at which kurnik replaces the tenant's Proxmox tokens (default 90). |

```shell
cd ~/kurnik-install
kubectl apply -f tenant-a.yaml
kubectl wait tenant/team-a --for=condition=Ready --timeout=5m
kubectl get tenant team-a
```

**Check:** `READY True` within about a minute. The row shows the pool
`kurnik-<ID>/team-a` and the vnet. On Proxmox: the pool
`kurnik-<ID>/team-a`, three users `kurnik-<ID>-team-a_capmox`, `_csi` and
`_ccm`, and a vnet in zone `kurnik`. From the management host the gateway
answers now: `ping -c 2 198.51.100.1`. If the tenant stays not Ready, its
conditions say why: `kubectl describe tenant team-a`.

## The quota

A cluster reserves quota for its largest size, **plus one spare machine of
each kind for rolling updates**:

- control plane: (replicas + 1) x `controlPlaneSize`
- each worker pool: (max(replicas, autoscaler maximum) + 1) x `workerSize`;
  a pool without `replicas` counts the nodes it has when they are more;
  a pool that sets `rollout.strategy.rollingUpdate.maxSurge` reserves that
  many spare machines, and at least one

<a id="machine-sizes"></a>Class `standard-v0.9.0` sizes, unless the cluster
sets the variables `controlPlaneSize` or `workerSize`:

| Machine | vCPUs | Memory GiB | Disk GiB |
| --- | --- | --- | --- |
| control plane | 2 | 4 | 40 |
| worker | 4 | 8 | 60 |

To set a size, add the variables under `topology` of the cluster in step 9
(and step 14), for example for a node with little memory:

```yaml
    variables:                      # next to version, controlPlane, workers
    - { name: controlPlaneSize, value: { vcpus: 2, memoryGiB: 3, diskGiB: 40 } }
    - { name: workerSize, value: { vcpus: 4, memoryGiB: 3, diskGiB: 60 } }
```

A field you leave out keeps the class's default. The control plane takes at
least 2 GiB of memory, disks at least 20 GiB; 3 GiB per machine is the
least this page was tested with.

So the cluster `web` below (1 control plane node, 2 workers) reserves:

| | vCPUs | Memory GiB | Disk GiB |
| --- | --- | --- | --- |
| control plane, (1 + 1) x | 4 | 8 | 80 |
| workers, (2 + 1) x | 12 | 24 | 180 |
| **total** | **16** | **32** | **260** |

and a cluster of 1 control plane node and 1 worker reserves 12 vCPUs, 24
GiB and 200 GiB. A tenant's quota must hold the sum of its clusters, and
`diskGiB` also its volumes. A cluster that does not fit is created but
stays paused until the quota allows it. Replacing a pool or changing the
size of its machines needs quota for the old and the new machines together
until the old ones are gone. Details:
[quick start, Quota](poc-quickstart.md#quota).

## 9. Create a cluster

`cluster-a.yaml`:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: web
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: standard-v0.9.0, namespace: kurnik-system }
    version: v1.36.7
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: 2 }
```

The namespace is `tenant-<tenant>`. Cluster names are at most 32
characters. The version must be one the class offers and have a template
(step 6).

```shell
kubectl apply -f cluster-a.yaml
clusterctl describe cluster web -n tenant-team-a
```

`kubectl apply` prints warnings with what the cluster reserves and whether
it waits. The cluster takes 5 to 15 minutes. Run `clusterctl describe`
again from time to time; three VMs from the tenant's VMID block appear in
the pool `kurnik-<ID>/team-a`. A fourth, `kurnik-<ID>-team-a-web-volumes` in
the pool `kurnik-<ID>/volume_owners`, never runs: it owns the cluster's
volumes on Proxmox. Leave it alone; it goes with the cluster. An event
`EtcdBackupFailed` in the first minutes is harmless when a later backup succeeds.

**Check:**

```shell
kubectl -n tenant-team-a wait cluster/web --for=condition=Available --timeout=30m
kubectl -n tenant-team-a get cluster web            # AVAILABLE True, PHASE Provisioned
kubectl -n tenant-team-a get machines               # 3 machines Running on v1.36.7
```

**If no machines appear**, the cluster was probably refused and waits
paused: `clusterctl describe` shows its `Available` condition `False` with
a reason such as `OverQuota`. These say why in full:

```shell
kubectl -n tenant-team-a get cluster web -o jsonpath='{.metadata.annotations.kurnik\.run/refused}{"\n"}'
kubectl -n tenant-team-a events --for cluster/web
```

For example `OverQuota: ... vcpus: 0 granted + 12 asked > 8; ...`. Fix it
by raising the quota (an administrator, `kubectl patch tenant team-a --type
merge -p '{"spec":{"quota":{"vcpus":32}}}'`) or by making the cluster
smaller; the cluster starts within about a minute once it fits.

## 10. Get into the cluster

As the platform's administrator, make yourself a kubeconfig that ends by
itself, here after 8 hours (at most `24h`). When a later step says
`Unauthorized`, it has ended: run the command again.

Tenant owners sign in with your identity provider instead, when `kurnik init`
got `--oidc-*` options ([quick start](poc-quickstart.md#a-tenant-and-a-cluster)).

```shell
cd ~/kurnik-install
kurnik kubeconfig web --tenant team-a --admin --lifetime 8h --output web-admin.kubeconfig
KUBECONFIG=web-admin.kubeconfig kubectl get nodes
```

**Check:** three nodes, all `Ready`. If the command times out, the route
from step 3 is missing.

## 11. Run an app with a volume and a load balancer

[`examples/hello.yaml`](examples/hello.yaml) is nginx serving a page it
writes to a 1 GiB volume, behind a `LoadBalancer` service:

```shell
KUBECONFIG=web-admin.kubeconfig kubectl apply -f ~/src/kurnik/docs/examples/hello.yaml
KUBECONFIG=web-admin.kubeconfig kubectl wait pvc/hello --for=jsonpath='{.status.phase}'=Bound --timeout=5m
KUBECONFIG=web-admin.kubeconfig kubectl rollout status deploy/hello --timeout=5m
KUBECONFIG=web-admin.kubeconfig kubectl wait svc/hello --for=jsonpath='{.status.loadBalancer.ingress[0].ip}' --timeout=10m
KUBECONFIG=web-admin.kubeconfig kubectl get pvc,svc hello
```

**Check:** the claim is `Bound`, the service's `EXTERNAL-IP` is the first
load balancer address (`198.51.100.200`), and

```shell
curl -s --retry 10 --retry-all-errors --retry-delay 3 http://198.51.100.200/
```

answers `hello from kurnik, /dev/sd<x> ...` (the volume's device). The
address answers a few seconds after it is assigned, once a node announces
it; it does not answer ping. On Proxmox the volume
`vm-<controller VMID>-pvc-...` is on the tenant's storage; the number is in
the cluster's annotation `kurnik.run/controller-vmid`.

## 12. Open the web console

The console is [Headlamp](https://headlamp.dev) with the kurnik plugin,
run locally with your own kubeconfig; it acts with exactly the rights of
that kubeconfig.

```shell
kurnik console      # built from source: kurnik console --image kurnik-console:dev
```

It prints the console's address, `http://127.0.0.1:4466/<random path>/`. If
something else holds port 4466, add `--port 4467`.

**Check:** the command ends without an error; it prints the address only
once the console answers there. Open the address (from another machine:
`ssh -L 4466:127.0.0.1:4466 <management host>`, then open it there), open
the cluster and choose **kurnik** in the sidebar: the tenant `team-a` with
its quota and the cluster `web`.

It listens on 127.0.0.1 only and answers only at that address. Whoever has
the address acts as your kubeconfig, here the administrator: do not share
it, and do not put it on a command line, which other users of the host can
read. When you no longer need the console, stop it: `kurnik console
--stop`. After a reboot, or after the management cluster is installed
again, run `kurnik console` again. More: [quick start,
Web console](poc-quickstart.md#web-console).

To give tenants' owners a console they sign in to with a browser, see
[The web console for your tenants](console.md).

## 13. Read the tenant's metrics

With `--monitoring-address`, every cluster sends its metrics to the
tenant's managed monitoring. Owners read them through the management
cluster's API with their own Kubernetes credentials. Queries must be
URL-encoded; this helper does it, so a pasted query is not mangled:

```shell
promq() {   # promq <tenant> '<PromQL>'
  kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/$1/prometheus/api/v1/query?query=$(jq -rn --arg q "$2" '$q|@uri')"
}
promq team-a 'sum by (job) (up)' | jq -r '.data.result[] | "\(.metric.job) \(.value[1])"'
```

**Check**, a few minutes after the cluster is up: five jobs,
`apiserver 1`, `kube-state-metrics 1`, and `node-exporter`, `kubelet`,
`cadvisor` with one per node (3). More queries:

```shell
promq team-a 'sum by (pod) (container_memory_working_set_bytes{namespace="default"})' | jq -c '.data.result[]'
promq team-a 'sum by (instance) (rate(node_cpu_seconds_total{mode!="idle"}[5m]))' | jq -c '.data.result[]'
```

Only the tenant's owners may read them. As the administrator you can act
as someone else to see that:

```shell
kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up" \
  --as owner-a --as-group team-a-admins | head -c 100; echo          # data
kubectl get --raw "/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up" \
  --as someone --as-group team-b-admins                               # Forbidden
```

If `up` returns no series, see
[Troubleshooting](troubleshooting.md#no-metrics).

## 14. A second tenant, and isolation

`tenant-b.yaml` is `tenant-a.yaml` with the name `team-b`, the subnet
`203.0.113.0/24` (gateway `.1`, addresses `.20-.99`, load balancer
`.200-.219`), owners `[group:team-b-admins]`, and a quota that holds one
cluster of 1 control plane node and 1 worker: `{ vcpus: 16, memoryGiB: 32,
diskGiB: 250, clusters: 1 }` (12/24/200 reserved, see
[the quota](#the-quota)). `cluster-b.yaml` is `cluster-a.yaml` with
namespace `tenant-team-b`, name `shop` and `replicas: 1` for `pool-1`.

```shell
kubectl apply -f tenant-b.yaml
kubectl wait tenant/team-b --for=condition=Ready --timeout=5m
kubectl apply -f cluster-b.yaml
kubectl -n tenant-team-b wait cluster/shop --for=condition=Available --timeout=30m
kurnik kubeconfig shop --tenant team-b --admin --lifetime 8h --output shop-admin.kubeconfig
KUBECONFIG=shop-admin.kubeconfig kubectl get nodes                  # 2 nodes Ready
```

**Check the network.** First a positive control: from a pod in team-a's
own cluster, its app answers, so a failure below means a block and not a
broken app:

```shell
KUBECONFIG=web-admin.kubeconfig kubectl run probe --rm -i --restart=Never --image=busybox:1.37 -- \
  wget -T 5 -qO- http://198.51.100.200/                       # hello from kurnik, ...
```

Then from a pod in team-b's cluster, team-a's app must not answer, while
the internet does:

```shell
KUBECONFIG=shop-admin.kubeconfig kubectl run probe --rm -i --restart=Never --image=busybox:1.37 -- \
  sh -c 'wget -T 5 -qO- http://198.51.100.200/ || echo BLOCKED; wget -T 5 -S -qO- http://example.com/ 2>&1 | head -1'
```

It prints `BLOCKED`, then an `HTTP/1.1` status line. The block is the
Proxmox firewall rules kurnik writes on each VM; `kubectl get tenant team-a
-o jsonpath='{.status.conditions[?(@.type=="Isolated")].status}'` prints
`True`.

**Check the API.** As a member of `team-b-admins`, the first command lists
`shop` and the other three are `Forbidden`:

```shell
kubectl get clusters -n tenant-team-b --as someone --as-group team-b-admins
kubectl get clusters -n tenant-team-a --as someone --as-group team-b-admins
kubectl get tenant team-a --as someone --as-group team-b-admins
kubectl get --raw '/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up' \
  --as someone --as-group team-b-admins
```

On Proxmox, team-b has its own pool `kurnik-<ID>/team-b` and users
`kurnik-<ID>-team-b_*`, whose permissions cover only that pool.

## 15. Uninstall

**Destructive.** This deletes every cluster with its VMs and all its volumes,
also those with reclaim policy `Retain` and those retained from clusters deleted before, every tenant, and the management cluster. Look at what it would delete first:

```shell
cd ~/kurnik-install
kurnik uninstall --all --token-file token          # shows what it would delete; deletes nothing
kurnik uninstall --all --token-file token --yes    # deletes; up to 10 minutes
```

It removes the installation whose kind cluster is named `kurnik`, whatever
your current kubectl context is; another one needs `--kind-cluster <name>`. It ends
with `kurnik is uninstalled`. `--all` also deletes what the
installation keeps on Proxmox (the platform user, roles, groups, bootstrap
storages, pools named `kurnik-<ID>*`) and needs the administrator token.
It never touches an object without the installation's prefix. On Proxmox it
deletes nothing while a pool of the installation still has a member or a
bootstrap storage still holds a volume, and names them: find out whose they
are before you delete anything.

**Check** (`<ID>` is the installation ID from step 7):

```shell
kind get clusters                                                   # no kurnik
. ~/kurnik-install/pve.sh
pve pools | jq -r '.data[].poolid' | grep '^kurnik-<ID>'            # nothing
pve access/users | jq -r '.data[].userid' | grep '^kurnik-<ID>'     # nothing
pve 'cluster/resources?type=vm' | jq -r '.data[] | select(.vmid >= 7000 and .vmid <= 7999) | "\(.vmid) \(.name)"'   # templates only
pve cluster/sdn/vnets | jq -r '.data[] | select(.zone == "kurnik") | .vnet'   # nothing
```

The [backups of the clusters](cluster-backup.md) go too, except in an S3 store
of your own: there they stay under `etcd/<ID>/` until you delete them. Only
the keys of `--backup-recipients-file`, or a `kurnik backup` of the management
cluster, can still open them.

The templates and the template pool stay, and so do the files in
`~/kurnik-install`: when you are done with kurnik, delete the administrator
token in Proxmox and the files `token` and `*.kubeconfig` here. `kurnik
console --stop` removes the console container. The sysctl file from step 2
stays until you remove it, and so do the routes from step 3; if you made the
systemd unit, remove it first, or it adds them again at the next boot:

```shell
sudo systemctl disable --now kurnik-routes.service && sudo rm /etc/systemd/system/kurnik-routes.service
sudo ip route del 198.51.100.0/24; sudo ip route del 203.0.113.0/24
```

Without `--all`, and what to delete by hand after that: [quick start,
Uninstall](poc-quickstart.md#uninstall).
