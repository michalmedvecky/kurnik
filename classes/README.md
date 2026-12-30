# classes

Cluster classes (team 1), one file per class release, applied into
`kurnik-system`. `standard/standard-v0.1.0.yaml` is the PoC class: kubeadm,
one or three control-plane nodes behind kube-vip, Ubuntu node images found by
the tags `kurnik-node-image` and `kube-v<version>`. Everything that depends on
the tenant arrives in the variable `kurnik`, which only the operator writes.

Every class carries the labels `kurnik.run/class-family` (`standard`,
`standard-ha`, `hosted`) and `kurnik.run/release`, and the annotation
`kurnik.run/kubernetes-versions`: the versions it offers, comma-separated,
recommended first (console contract C5). The operator's webhook refuses any
other version when a cluster is created or its version or class changes;
`classes_test.go` checks every class carries all three.

`standard/standard-v0.2.0.yaml` is the same class with kubelet serving
certificates signed by the cluster CA (`rotate-server-certificates`), which
the approver of its add-on set signs for the addresses in
`kurnik.network.nodePrefixes`; the operator writes that field only for a
class whose schema declares it, and removes it from a cluster whose class
does not (Cluster API refuses every update of such a cluster, its deletion
included).

`standard/standard-v0.3.0.yaml` is v0.2.0 with longer kubeadm timeouts in
the init and join configurations (5 minutes per API call, 10 for the
control plane components and the kubelet to come up), so a slow node, for
example under nested virtualisation, still initialises (issue 108). A node
that never comes up is now replaced by the machine health check's node
startup timeout (15 minutes) before kubeadm gives up, so look for the cause
in the Machine's conditions and the VM's console rather than in kubeadm's
output.

`standard/standard-v0.3.1.yaml` is v0.3.0 whose nodes hand their
`LoadBalancer` addresses over before they are removed. One node announces an
address (Cilium L2 announcements), and a node that just goes leaves it silent
until a lease runs out. Its add-on set therefore keeps control-plane nodes
and leaving workers from announcing. Workers carry a Cluster API pre-drain
hook: when a Machine is deleted, the operator (`address-handover`) waits until
the cluster's other workers have been `Ready` for 45 seconds and Cilium on them
answers on its health port (5 minutes at most), because a node that has just joined can take an address before its
network answers for it. Then it labels the Machine
`node.cluster.x-k8s.io/kurnik-leaving`, Cluster API copies the label to the
node, and after 10 seconds the operator removes the hook and the drain
begins. While the operator is down, workers of this class are not removed;
deleting a whole cluster does not wait.

`standard/standard-v0.4.0.yaml` is v0.3.1 with the variable `nodeOS`
(`ubuntu`, the default, or `flatcar`), which picks the node template by its
tag `os-flatcar` and, for Flatcar, gives the nodes Ignition instead of
cloud-init ([decision 0036](../dev-docs/decisions/0036-node-os-variable.md)).
Its add-on set lets the cluster autoscaler empty a node that runs an add-on.

`standard/standard-v0.5.0.yaml` is v0.4.0 with what a restore of etcd needs
([decision 0039](../dev-docs/decisions/0039-workload-etcd-backup.md)): a file
on control-plane nodes with the script of the Secret `<cluster>-etcd-restore`,
which runs before kubeadm and does nothing unless a restore is under way, and
an exception from kubeadm's check that etcd's directory is empty. It is also
the first release that running clusters can move to. Its add-on set is that of
v0.4.0.

`standard/standard-v0.6.0.yaml` is v0.5.0 offering Kubernetes 1.37 besides
1.36. Kubernetes 1.37 brings etcd 3.7, whose
[upgrade guide](https://etcd.io/docs/v3.7/upgrades/upgrade_3_7/) wants every
member at 3.6.11 or later first, while kubeadm gives 1.36 etcd 3.6.8. So the
class sets etcd 3.6.17 for clusters of 1.36: a new cluster starts with it, and
one that moves from an older release gets it with the move, before it can go to
1.37. The node templates hold only kubeadm's own etcd image, so a
control-plane node of 1.36 pulls 3.6.17 from registry.k8s.io when it is made,
and so does a restore; an installation without that registry needs the image in
its template. Look at this again with every Kubernetes minor version a class adds.
`hosted/hosted-v0.2.0.yaml` is hosted-v0.1.0 offering 1.37 as well; its etcd is
the operator's and stays at 3.6 for both. The add-on sets of the two releases
are those of their predecessors. Cilium 1.20 names 1.36 as the
newest version it is tested with; the end-to-end suite runs it on 1.37. The
recommended version stays 1.36.7, whose node image the installation guide
builds. Clusters of class `hosted` cannot move between releases yet
(decision 0038), so one made from hosted-v0.1.0 stays on 1.36. The suite goes
from 1.36.7 to 1.37.4; the step to 1.36.8 passed with v0.4.0 and is not run any
more.

`standard/standard-v0.7.0.yaml` is v0.6.0 with the settings the
[CIS benchmark](../docs/cis-benchmark.md) found missing and spec section 8 asks
for: an audit log, Pod Security `baseline` in every namespace that does not
choose otherwise, the kubelets' certificates checked by the API server, the
runtime's seccomp profile and a limit of 4096 process IDs for every pod, no new
Service with `externalIPs`, and no TLS 1.2 ciphers without forward secrecy and
authenticated encryption. Its API server reads the identity provider from a file,
`/etc/kubernetes/kurnik/authentication.yaml`, instead of the `--oidc-*` flags, which
cannot limit the life of a token (`maxTokenLifetimeMinutes` in the variable `oidc`,
[decision 0040](../dev-docs/decisions/0040-sign-in-that-ends.md)). Its images, and those of its add-on set, are pinned by
digest. `hosted/hosted-v0.3.0.yaml` is hosted-v0.2.0 with the same; its API
server reads the settings from the ConfigMap `<cluster>-apiserver`, which the
operator writes (`internal/controller/hosted_admission.yaml` and
`hosted_audit_policy.yaml`, the same text as the files in class standard), and
its audit log is the container's output in the management cluster. A change of
either file changes running hosted clusters, so treat both as released too.

`standard/standard-v0.8.0.yaml` is v0.7.0 whose nodes announce `LoadBalancer`
addresses with MetalLB instead of Cilium
([decision 0043](../dev-docs/decisions/0043-metallb-announces-addresses.md)): they
agree among themselves who answers, so an address stays up while the cluster's API
is away. Cilium still gives the addresses to services. The class itself is v0.7.0's
but for the names. A new worker announces nothing until the operator has labelled it
`kurnik-settled` (`internal/controller/address_handover.go`). `hosted/hosted-v0.4.0.yaml` is hosted-v0.3.0 with the same. Every
later release keeps the names of the three charts, or a move would uninstall one
while it announces.

`hosted/hosted-v0.5.0.yaml` is v0.4.0 whose API servers leave the endpoint of the
Service `default/kubernetes` alone. The two replicas share one address, and each one that
stopped took it out of the Service, so pods lost the API for up to 10 seconds. The
chart `kurnik-api-endpoint` of its add-on set writes the endpoint instead. Nothing puts it back when a
cluster's administrator deletes it.

`standard/standard-v0.9.0.yaml` is v0.8.0 whose kube-vip keeps running when
`kubeadm init` ends. kube-vip needs another kubeconfig during `init` than after it,
and earlier releases changed the path in its manifest for that. The kubelet then
replaced the pod, and the API's address was gone until the new one ran: for over a
minute in 5 of 18 new clusters, for about 13 seconds in others (issue 274). Now the
manifest names the link `/etc/kubernetes/kube-vip.conf`, and only the link changes.
Every later release must keep that; `TestStaticPodsStayAfterInit` checks it.

`hosted/hosted-v0.6.0.yaml` is v0.5.0 whose Cilium has `socketLB.hostNamespaceOnly`.
A hosted API server calls webhooks through the Konnectivity agents, pods on every
node, and any of them may make the connection. Cilium tells the nodes about a new
Service up to half a second apart, and before this setting a connection that came
too early kept the Service's address and was lost until its timeout (issue 291).
Every later release must keep that; `TestHostedServicesFromPods` checks it. The API
servers of class `standard` run in the host network, so the setting would not help
there; the failure has not been seen in `standard`.

## Releases never change

A class release and its add-on set never change once they are on `main`
([decision 0033](../dev-docs/decisions/0033-class-releases-never-change.md)):
Cluster API refuses changes to the templates of an applied class, and a
cluster of the release would roll or lose its add-ons. A change goes into a
new release: copy both files to the next release name, change the copy, and
add both to `released.sha256` (`sha256sum <files> >> classes/released.sha256`).
`TestReleasedClassesUnchanged` fails when a listed file changes or a class or
add-on file is not listed.

## Moving a cluster to a newer release

A running cluster moves when its owner changes
`spec.topology.classRef.name`
([decision 0038](../dev-docs/decisions/0038-class-moves.md)). A class takes
clusters only from the releases in its annotation `kurnik.run/moves-from`
(comma-separated); without it the webhook refuses the move with
`[ClassChange]`. `standard-v0.5.0` is the first release with the annotation and
takes all earlier ones. A release may list another one only when:

- its add-ons work on nodes of that release, because the add-ons change
  first and the nodes after them;
- its charts have the same release names and namespaces; a renamed chart is
  uninstalled and installed again;
- the end-to-end suite has moved a cluster between the two, or from an even
  older one whose add-ons and nodes differ from the new release's at least as
  much. `TestClassMove` moves from the oldest release.

The webhook pauses the cluster and records the move in the annotation
`kurnik.run/class-move`; the operator does the rest
(`internal/controller/class_move.go`).
