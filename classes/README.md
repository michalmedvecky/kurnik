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
