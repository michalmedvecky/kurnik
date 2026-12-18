# addons

Add-on sets (team 1): Cluster API add-on provider `HelmChartProxy` objects
labelled `kurnik.run/addon-set: <class release>`. The operator copies them into
each tenant namespace; a cluster gets the set of its class release. The PoC
set installs Cilium (kube-proxy replacement, L2 announcements), the
LoadBalancer address pool from the cluster's claimed addresses, the node half
of the Proxmox CSI plugin with the default StorageClass, an approver for the
kubelets' serving certificates, metrics-server, and the metrics collector for managed monitoring
([contract section 5](../dev-docs/contracts/monitoring.md)).
