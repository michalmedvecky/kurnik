# CIS Kubernetes Benchmark

What the [CIS Kubernetes Benchmark](https://www.cisecurity.org/benchmark/kubernetes)
says about a new cluster of each class, before anything of yours runs in it.
Use it to answer an auditor, and to see what is left for you to decide.

| | |
| --- | --- |
| Classes | `standard-v0.8.0` with Ubuntu and with Flatcar nodes, `hosted-v0.4.0` |
| Benchmark | `cis-2.0`, the newest that kube-bench has. It is written for Kubernetes 1.34 and 1.35; these clusters run 1.36 and 1.37 |
| Tool | [kube-bench](https://github.com/aquasecurity/kube-bench) v0.17.0 |

The end-to-end suite runs the benchmark on every change of the code and
compares which checks do not pass with the table below. A check that begins to
fail, or a row whose checks pass by now, fails the suite. Ubuntu and Flatcar nodes give the same results.
Clusters of older releases have more gaps: an audit log, Pod Security by default
and the other settings listed in [Move a cluster to a newer class](class-moves.md)
came with these two.

## What does not pass

Every check that is not in this table passes. The verdicts:

- **gap**: a real weakness of the class, to be fixed in a later release.
- **accepted**: kurnik does it differently on purpose.
- **not applicable**: the check looks for something these clusters do not have.
- **yours**: depends on what you run in the cluster and whom you let in. The
  benchmark has no automatic test for most of these.

| Checks | Class | Verdict | Why |
| --- | --- | --- | --- |
| 1.1.9, 1.1.10 | standard | accepted | The check does not look where the network's file is. Cilium writes it, `/etc/cni/net.d/05-cilium.conflist`, as root with mode 600, which is what the benchmark asks for. |
| 1.1.12 | standard | accepted | kubeadm runs etcd as root, so root owns its data. Nobody else can read the directory (1.1.11 passes). |
| 1.2.1 | standard, hosted | accepted | Health checks and joining nodes ask the API server before they have an identity. Without a sign-in one gets health, the version and the public cluster information, nothing else. |
| 1.2.9 | standard, hosted | accepted | Kubernetes limits requests by priority and fairness instead, which is on by default. |
| 1.2.11 | standard, hosted | accepted | It would make every pod start depend on the registry. In a cluster shared by people who must not use each other's private images, set `imagePullPolicy: Always`. |
| 1.2.17, 1.2.18, 1.2.19 | hosted | accepted | The audit log is the output of the API server's container in the management cluster, where the tenant cannot change it. The node there rotates it, not the API server. See [the audit log](#the-audit-log). |
| 1.2.20 | standard, hosted | accepted | The default of 60 seconds is what the benchmark recommends for most clusters. |
| 1.2.27, 1.2.28 | standard, hosted | gap | Secrets are not encrypted in etcd's own files. The backups kurnik takes are. |
| 1.2.30 | standard, hosted | accepted | Kubernetes lets a pod's token live on after its hour for programs that do not read the renewed one. Without this they would lose the API after an hour. |
| 1.3.7, 1.4.2 | hosted | accepted | The health checks of the pod need its address. A network policy lets nobody else in, and both ask for a sign-in. |
| 2.4, 2.5 | hosted | not applicable | Its etcd is one member. The port for peers listens on `127.0.0.1` in its pod. |
| 3.1.1, 3.1.2, 3.1.3 | standard, hosted | yours | Give people access through your identity provider, not with certificates or tokens. The kubeconfig in the tenant's namespace is for emergencies. |
| 3.2.2 | standard, hosted | accepted | A question for a person. The log says who did what to which object and when, also for Secrets, `exec` and tokens, and never holds the content of an object. |
| 4.1.3, 4.1.4, 4.3.1 | standard, hosted | not applicable | There is no kube-proxy; Cilium does its work. |
| 4.2.9 | standard, hosted | accepted | The kubelet gets its certificate from the cluster CA and renews it by itself (4.2.10 and 4.2.11 pass), so no file is named. |
| 5.1.1 | standard, hosted | accepted | Two bindings are meant to be there: kubeadm's, for the administrator's kubeconfig, and, with an identity provider, that of the tenant's owners. |
| 5.1.3, 5.1.5, 5.1.6 | standard, hosted | yours | What is found in a new cluster belongs to Kubernetes and to the add-ons, which need the API. |
| 5.1.7, 5.1.8, 5.1.9, 5.1.10, 5.1.11, 5.1.12, 5.1.13 | standard, hosted | yours | Roles you give to people and applications. |
| 5.2.1 | standard, hosted | accepted | A question for a person; the answer is yes, Pod Security Admission enforces `baseline` in every namespace that does not choose otherwise. |
| 5.2.2, 5.2.3, 5.2.5, 5.2.7, 5.2.8, 5.2.9, 5.2.10, 5.2.11, 5.2.12 | standard, hosted | yours | `baseline` refuses most of it; a namespace labelled `restricted` refuses the rest. In a new cluster only the control plane, Cilium, MetalLB, the storage driver and the node metrics use the host. |
| 5.3.1 | standard, hosted | accepted | A question for a person; the answer is yes, Cilium enforces NetworkPolicies. |
| 5.3.2 | standard, hosted | yours | kurnik sets none in your namespaces. |
| 5.4.1, 5.4.2, 5.5.1, 5.6.1, 5.6.2, 5.6.3, 5.6.4 | standard, hosted | yours | How you run your applications. |

## The audit log

It says who did what to which object, and never holds the content of an object.
Neither class keeps it for long, or sends it anywhere:

- `standard`: `/var/log/kubernetes/audit/audit.log` on each control-plane node,
  at most 30 days, 10 old files of 100 MB each. It goes when the node is
  replaced, so also with every upgrade and move to a newer class.
- `hosted`: the output of the API server's container in the management cluster.
  The node there keeps only the newest part, 50 MiB with the kubelet's defaults,
  so a busy tenant pushes older entries out, and it goes with the pod. The
  platform's administrator reads it, for cluster `web` of tenant `team-a`, with:

  ```shell
  kubectl logs -n tenant-team-a -l component.kamaji.clastix.io/datastore=tenant-team-a.web -c kube-apiserver --tail=-1 --prefix
  ```

  That shows only the newest file, at most 10 MiB. The older ones are on the
  management cluster's node, in the pod's directory under `/var/log/pods`.

If you have to keep it, or it has to survive someone who broke into a
control-plane node, collect it with a log agent and store it elsewhere.

## What was not looked at

- Whether every signed-in user can read Secrets: 5.1.2 passes, but kube-bench asks
  for the three verbs as if they were one, so it always passes. Ask yourself:
  `kubectl auth can-i list secrets -A --as=x --as-group=system:authenticated`. The
  answer is no unless you allowed it.
- The checks of section 1.1, files of the control plane, for `hosted`: there are
  no such files on any node.
- The management cluster, Proxmox and the operating system of the nodes. The
  benchmark is about Kubernetes only.

## Run it yourself

[kube-bench.yaml](examples/kube-bench.yaml) is what the end-to-end suite runs. As
an administrator of the cluster, from the root of the kurnik repository:

```shell
kubectl apply -f docs/examples/kube-bench.yaml
kubectl wait -n cis --for=condition=Complete job --all --timeout=5m
kubectl logs -n cis job/control-plane
kubectl logs -n cis job/worker
kubectl delete -f docs/examples/kube-bench.yaml
```

A cluster of class `hosted` has no node for the job `control-plane`; leave it out,
and name only the job `worker` in the commands.

**Check:** the lines `[FAIL]` and `[WARN]` name the checks of the table above.
kube-bench's own `job.yaml` has no access to the cluster's API, so its results of
section 5 say nothing. What your applications add shows up in section 5.
