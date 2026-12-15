# classes

Cluster classes (team 1), one file per class release, applied into
`kurnik-system`. `standard/standard-v0.1.0.yaml` is the PoC class: kubeadm,
one or three control-plane nodes behind kube-vip, Ubuntu node images found by
the tags `kurnik-node-image` and `kube-v<version>`. Everything that depends on
the tenant arrives in the variable `kurnik`, which only the operator writes.
