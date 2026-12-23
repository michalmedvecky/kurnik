# CIS Kubernetes Benchmark

What the [CIS Kubernetes Benchmark](https://www.cisecurity.org/benchmark/kubernetes)
says about a new cluster of class `standard`, before anything of yours runs in it.
Use it to answer an auditor, and to see what is left for you to decide.

| | |
| --- | --- |
| Class | `standard-v0.6.0` with Ubuntu and with Flatcar nodes |
| Benchmark | `cis-2.0`, the newest that kube-bench has. It is written for Kubernetes 1.34 and 1.35; these clusters run 1.36 and 1.37 |
| Tool | [kube-bench](https://github.com/aquasecurity/kube-bench) v0.17.0 |

The end-to-end suite runs the benchmark on every change of the code and
compares which checks do not pass with the table below. A check that begins to
fail, or a row whose checks pass by now, fails the suite. Ubuntu and Flatcar nodes give the same results.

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
| 1.2.1 | standard | accepted | Health checks and joining nodes ask the API server before they have an identity. Without a sign-in one gets health, the version and the public cluster information, nothing else. |
| 1.2.3 | standard | gap | Whoever may create a Service can claim any address with `spec.externalIPs`. |
| 1.2.5 | standard | gap | The API server does not check the kubelets' certificates, although the cluster CA signs them. |
| 1.2.9 | standard | accepted | Kubernetes limits requests by priority and fairness instead, which is on by default. |
| 1.2.11 | standard | accepted | It would make every pod start depend on the registry. In a cluster shared by people who must not use each other's private images, set `imagePullPolicy: Always`. |
| 1.2.16, 1.2.17, 1.2.18, 1.2.19, 3.2.1, 3.2.2 | standard | gap | There is no audit log. |
| 1.2.20 | standard | accepted | The default of 60 seconds is what the benchmark recommends for most clusters. |
| 1.2.27, 1.2.28 | standard | gap | Secrets are not encrypted in etcd's own files. The backups kurnik takes are. |
| 1.2.29, 4.2.12 | standard | gap | The list of TLS 1.2 ciphers is Go's default, which still has some without authenticated encryption. |
| 1.2.30 | standard | accepted | Kubernetes lets a pod's token live on after its hour for programs that do not read the renewed one. Without this they would lose the API after an hour. |
| 3.1.1, 3.1.2, 3.1.3 | standard | yours | Give people access through your identity provider, not with certificates or tokens. The kubeconfig in the tenant's namespace is for emergencies. |
| 4.1.1, 4.1.9 | standard | gap | The kubelet's service and configuration files are readable by every user of the node (mode 644). They hold no secret, and nodes have no users to sign in. |
| 4.1.3, 4.1.4, 4.3.1 | standard | not applicable | There is no kube-proxy; Cilium does its work. |
| 4.2.9 | standard | accepted | The kubelet gets its certificate from the cluster CA and renews it by itself (4.2.10 and 4.2.11 pass), so no file is named. |
| 4.2.13 | standard | gap | A pod can use up the node's process IDs. |
| 4.2.14 | standard | gap | Containers run without the runtime's seccomp profile unless they ask for it. |
| 5.1.1 | standard | accepted | Two bindings are meant to be there: kubeadm's, for the administrator's kubeconfig, and, with an identity provider, that of the tenant's owners. |
| 5.1.3, 5.1.5, 5.1.6 | standard | yours | What is found in a new cluster belongs to Kubernetes and to the add-ons, which need the API. |
| 5.1.7, 5.1.8, 5.1.9, 5.1.10, 5.1.11, 5.1.12, 5.1.13 | standard | yours | Roles you give to people and applications. |
| 5.2.1 | standard | gap | Pod Security Admission runs, but no level is set. Until then, label your namespaces: `kubectl label ns <namespace> pod-security.kubernetes.io/enforce=baseline`. |
| 5.2.2, 5.2.3, 5.2.5, 5.2.7, 5.2.8, 5.2.9, 5.2.10, 5.2.11, 5.2.12 | standard | yours | Follows from the level of 5.2.1. In a new cluster only the control plane, Cilium, the storage driver and the node metrics use the host. |
| 5.3.1 | standard | accepted | A question for a person; the answer is yes, Cilium enforces NetworkPolicies. |
| 5.3.2 | standard | yours | kurnik sets none in your namespaces. |
| 5.4.1, 5.4.2, 5.5.1, 5.6.1, 5.6.2, 5.6.3, 5.6.4 | standard | yours | How you run your applications. |

## What was not looked at

- Whether every signed-in user can read Secrets: 5.1.2 passes, but kube-bench asks
  for the three verbs as if they were one, so it always passes. Ask yourself:
  `kubectl auth can-i list secrets -A --as=x --as-group=system:authenticated`. The
  answer is no unless you allowed it.
- Class `hosted`, whose control plane runs as pods of the management cluster and
  needs the checks run there. Its results follow with a later release.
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

**Check:** the lines `[FAIL]` and `[WARN]` name the checks of the table above.
kube-bench's own `job.yaml` has no access to the cluster's API, so its results of
section 5 say nothing. What your applications add shows up in section 5.
