# addons

Add-on sets (team 1): Cluster API add-on provider `HelmChartProxy` objects
labelled `kurnik.run/addon-set: <class release>`. The operator copies them into
each tenant namespace; a cluster gets the set of its class release. Set
`standard-v0.1.0` installs Cilium (kube-proxy replacement, L2 announcements),
the LoadBalancer address pool from the cluster's claimed addresses, the node
half of the Proxmox CSI plugin with the default StorageClass, metrics-server
(which does not verify kubelets), and the metrics collector for managed
monitoring ([contract section 5](../dev-docs/contracts/monitoring.md)). Set
`standard-v0.2.0` adds an approver for the kubelets' serving certificates, and
its metrics-server and collector verify kubelets against the cluster CA. Set
`standard-v0.3.0` is the same as `standard-v0.2.0`; it exists because every
class release has its own set. Set `standard-v0.3.1` lets only workers that
stay announce `LoadBalancer` addresses. Set `standard-v0.4.0` adds disruption
budgets and marks the pods whose volume holds nothing to keep, so the cluster
autoscaler can remove a node they run on. Set `standard-v0.5.0` is the same as
`standard-v0.4.0`, and set `standard-v0.6.0` too. Set `standard-v0.7.0` pins
its images by digest. Set `standard-v0.8.0` adds MetalLB, whose speakers announce
the addresses in place of Cilium. Two charts belong together: `kurnik-metallb`
with the speakers, from our own manifest because MetalLB's chart cannot leave out
its webhook (decision 0043), and `kurnik-loadbalancer` with the pool, which in a cluster that comes from an older set waits until the speakers run
before it takes Cilium's announcement policy away. Set `standard-v0.9.0` is the same as `standard-v0.8.0`.
Set `hosted-v0.5.0` adds the chart `kurnik-api-endpoint`, the endpoint of the Service
`default/kubernetes`. Set `hosted-v0.6.0` sets Cilium's `socketLB.hostNamespaceOnly`.
A released set never changes
([decision 0033](../dev-docs/decisions/0033-class-releases-never-change.md),
`classes/released.sha256`).
