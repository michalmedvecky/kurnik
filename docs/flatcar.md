# Flatcar nodes

The nodes of a cluster run Ubuntu 24.04 unless you choose
[Flatcar Container Linux](https://www.flatcar.org/): a small system with a
read-only `/usr` and no package manager. Either way a node is never patched;
an update replaces it with one from a newer template.

You need class `standard-v0.4.0` or newer, and a Flatcar node template beside
the Ubuntu one (or instead of it, when no cluster uses Ubuntu).

## 1. Prepare an older installation

Skip this if you installed with the kurnik that brought this page. Otherwise
update the source and build the CLI and the images again
([install page](install.md), step 4), then run `kurnik init` with the same
options as before. It adds class `standard-v0.4.0` and turns on what Flatcar
needs in Cluster API (the feature gate `KubeadmBootstrapFormatIgnition`,
alpha upstream), and says so: `turning on KubeadmBootstrapFormatIgnition`.

## 2. Make the template

On the machine that builds node images (step 6 of the
[install page](install.md) says what it needs), with `sudo` rights, because
the script mounts the finished image. `BUILD` must be a new directory for
each run:

```shell
cd ~/src/kurnik
KUBERNETES_VERSION=v1.36.7 BUILD=$HOME/kurnik-image/flatcar-$(date +%s) \
  test/nested/node-image-flatcar.sh ~/kurnik-image/flatcar-v1.36.7.qcow2
```

On the management host, import it with `--os flatcar` and a VMID of its own:

```shell
cd ~/kurnik-install
kurnik image import --environment environment.yaml --token-file token \
  --file ~/kurnik-image/flatcar-v1.36.7.qcow2 --kubernetes-version v1.36.7 \
  --os flatcar --vmid 7002 --import-storage local
```

The template is called `kurnik-flatcar-kube-v1.36.7` and has the tag
`os-flatcar` besides the two of every node template.

## 3. Choose it for a cluster

Set the variable `nodeOS` when you create the cluster:

```yaml
spec:
  topology:
    classRef: { name: standard-v0.4.0, namespace: kurnik-system }
    variables:
    - { name: nodeOS, value: flatcar }
```

or for one worker pool only:

```yaml
      machineDeployments:
      - class: worker
        name: flatcar
        replicas: 1
        variables:
          overrides:
          - { name: nodeOS, value: flatcar }
```

**Check**, with the cluster's kubeconfig:

```shell
kubectl get nodes -o wide   # OS-IMAGE says Flatcar Container Linux
```

## Good to know

- Without a template for the cluster's Kubernetes version and operating
  system, its machines stay `Provisioning` and say that no template was found:
  `kubectl -n tenant-<tenant> describe proxmoxmachines`.
- Nodes have no SSH key and no console login. Flatcar's own updates are
  switched off: a node would reboot behind Cluster API's back. Build a new
  template instead.
- Choose the operating system when you create the cluster or the pool.
  Changing it later replaces the nodes and has not been tested.
- A [newer Kubernetes](upgrade-kubernetes.md) needs a new Flatcar template. In
  a cluster with pools of both systems, it needs one of each.
- Not tested yet either: volumes on shared LVM, and more than one
  control-plane node.
