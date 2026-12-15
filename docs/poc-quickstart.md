# Quick start (proof of concept)

This page installs the kurnik proof of concept and creates a first cluster.
The PoC runs its management cluster in kind on your workstation; a release
will move it onto Proxmox. Everything here may still change.

## What you need

On Proxmox VE 9.2 or later:

- An API token for kurnik, `user@realm!name` and its secret. In the PoC it
  needs `Administrator`. kurnik's guard refuses calls on objects outside
  what the `ProxmoxEnvironment` below allows (VMIDs, pools, zone, kurnik's
  own users, roles and storages); it checks object names, not every
  parameter, so it is a safety net, not a privilege boundary.
- A block of free VMIDs, for example `7000-7999`.
- An SDN zone of type Simple for the tenant networks, for example `kurnik`.
- A shared storage for disks, for example `san`.
- A pool holding node templates, for example `kurnik-images`. A template is
  an Ubuntu 24.04 image built with image-builder's `qemu` cloud-image target,
  with `qemu-guest-agent`, **without a network device**, tagged
  `kurnik-node-image` and `kube-v<Kubernetes version>`.

On the workstation: Docker, `kind`, `kubectl`, `clusterctl` v1.15, and a route
to the tenant networks (the SDN zone's subnets) through a Proxmox node.

## Install

Describe the Proxmox cluster in a file, here `environment.yaml`
(documentation addresses; use yours):

```yaml
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: lab
spec:
  endpoint:
    urls: [https://pve1.example.com:8006]
    insecureSkipVerify: true        # or caBundle: <PEM>
  nodes: [pve1]
  templatePool: kurnik-images
  storage: [san]
  network:
    zone: kurnik
    dnsServers: [192.0.2.53]
  vmidRange: { start: 7300, end: 7999 }
```

Put the token in a file readable only by you, one line
`user@realm!name=secret`, and run:

```shell
kurnik init --environment environment.yaml --token-file token
```

`kurnik init` creates the kind cluster `kurnik`, installs Cluster API, the
Proxmox provider (without credentials of its own: every cluster uses its
tenant's token), the IPAM and Helm add-on providers and the tenant operator,
stores the token, creates the environment and applies the cluster classes. It
ends when the environment has reached Proxmox; if it cannot, it prints why.

## A tenant and a cluster

A tenant is a team with its own Proxmox pool, tokens, VMIDs, network and
quota:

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
  storage: [san]
  owners: [group:team-a-admins]
```

`kubectl apply -f tenant.yaml`, then wait for `kubectl get tenant team-a` to
show `Ready`. The tenant's namespace is `tenant-team-a`. A cluster:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: web
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: standard-v0.1.0, namespace: kurnik-system }
    version: v1.36.7
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: 2 }
```

kurnik checks the cluster against the tenant's quota, gives it an API address
and load balancer addresses, and starts it. If it does not fit, the cluster
stays paused and says why:

```shell
kubectl -n tenant-team-a get cluster web -o jsonpath='{.metadata.annotations.kurnik\.run/refused}'
```

The kubeconfig is in the Secret `web-kubeconfig`, key `value`; in the PoC
only the platform's administrator can read it (tenant owners have no read
on Secrets yet), so hand it to the tenant. The cluster
comes with Cilium, a `LoadBalancer` implementation on the tenant's addresses
and the default StorageClass `kurnik-default` on the tenant's storage.

Deleting the cluster deletes its VMs and volumes. Deleting the tenant deletes
its Proxmox pool, user, tokens and network; it waits until the tenant has no
cluster.
