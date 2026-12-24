/*
Copyright 2026 The kurnik authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Quota of a tenant.
type Quota struct {
	VCPUs     int `json:"vcpus"`
	MemoryGiB int `json:"memoryGiB"`
	DiskGiB   int `json:"diskGiB"`
	Clusters  int `json:"clusters"`
}

// TenantQuota is what a tenant may take: Proxmox resources, which admission
// enforces, managed monitoring (decision 0031) and backups (decision 0039).
type TenantQuota struct {
	Quota `json:",inline"`
	// metrics limits the tenant's managed monitoring. The operator writes
	// these into the metrics backend's limits for the tenant.
	// +kubebuilder:default={}
	// +optional
	Metrics MetricsQuota `json:"metrics,omitempty"`
	// etcdBackups limits the backups of the tenant's clusters.
	// +kubebuilder:default={}
	// +optional
	EtcdBackups EtcdBackupsQuota `json:"etcdBackups,omitempty"`
}

// EtcdBackupsQuota is the part of a tenant's quota for backups of its
// clusters' etcd (decision 0039).
type EtcdBackupsQuota struct {
	// storageGiB is how much the tenant's stored snapshots may take together.
	// A new snapshot that does not fit is skipped and reported; none is
	// deleted to make room. 0 turns backups off for the tenant.
	// +kubebuilder:default=10
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100000
	// +optional
	StorageGiB *int32 `json:"storageGiB,omitempty"`
}

// MetricsQuota is the metrics part of a tenant's quota (decision 0031).
// Storage is not limited in bytes: it follows from active series and
// retention.
type MetricsQuota struct {
	// activeSeries is the most series the tenant's clusters may keep active
	// together; writes of more are refused. 0 turns managed monitoring off
	// for the tenant: its clusters get no credentials for it.
	// +kubebuilder:default=100000
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100000000
	// +optional
	ActiveSeries *int64 `json:"activeSeries,omitempty"`
	// samplesPerSecond is the most samples per second the tenant may write
	// together, averaged; short bursts of twenty times as much pass.
	// +kubebuilder:default=20000
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100000000
	// +optional
	SamplesPerSecond *int64 `json:"samplesPerSecond,omitempty"`
	// retentionDays is how long the tenant's metrics are kept.
	// +kubebuilder:default=30
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=3650
	// +optional
	RetentionDays *int32 `json:"retentionDays,omitempty"`
}

// Subnet of a tenant network.
type Subnet struct {
	// cidr of the tenant network, e.g. 198.51.100.0/24.
	CIDR string `json:"cidr"`
	// gateway of the tenant network.
	Gateway string `json:"gateway"`
	// addresses for nodes and API servers, ranges like 198.51.100.100-198.51.100.199.
	// +kubebuilder:validation:MinItems=1
	Addresses []string `json:"addresses"`
	// loadBalancerAddresses for Services of type LoadBalancer.
	// +optional
	LoadBalancerAddresses []string `json:"loadBalancerAddresses,omitempty"`
}

// TenantNetwork is one network per tenant.
type TenantNetwork struct {
	// subnets: exactly one, IPv4, in 0.1.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=1
	Subnets []Subnet `json:"subnets"`
	// dnsServers instead of the environment's.
	// +optional
	DNSServers []string `json:"dnsServers,omitempty"`
	// existingVnet names a vnet or bridge the Proxmox administrator prepared,
	// instead of letting the operator create a vnet ("localnetwork/vmbr0" style
	// for a plain bridge: zone/name).
	// +optional
	ExistingVnet string `json:"existingVnet,omitempty"`
	// snat lets the operator's vnet masquerade traffic leaving the tenant
	// network through the Proxmox node. PoC field for sites without a router
	// for tenant networks; not in the API contract.
	// +optional
	SNAT bool `json:"snat,omitempty"`
}

// TenantSpec is what a platform administrator writes.
type TenantSpec struct {
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="environmentName is immutable"
	EnvironmentName string        `json:"environmentName"`
	Quota           TenantQuota   `json:"quota"`
	Network         TenantNetwork `json:"network"`
	// storage IDs this tenant may use; the first is the default. Only IDs the
	// environment also lists count. Removing one takes the tenant's right to
	// allocate on it away: its volumes there can no longer be attached.
	// +kubebuilder:validation:MinItems=1
	Storage []string `json:"storage"`
	// owners: group:<name> or user:<name>.
	// +optional
	Owners []string `json:"owners,omitempty"`
	// oidcClientID is the client ID the tenant's clusters expect at the
	// installation's identity provider, so that a token is good only in the
	// tenant's own clusters. Register the client there first. Without it, the
	// clusters expect the installation's client ID. It reaches new clusters,
	// and running ones when they move to a newer class.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +optional
	OIDCClientID string `json:"oidcClientID,omitempty"`
	// tokenMaxAgeDays: the operator replaces each of the tenant's Proxmox
	// tokens before it reaches this age, and removes the old token once
	// every consumer uses the new one.
	// +kubebuilder:default=90
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=3650
	// +optional
	TokenMaxAgeDays int `json:"tokenMaxAgeDays,omitempty"`
}

// TenantProxmoxStatus names what the tenant has on Proxmox.
type TenantProxmoxStatus struct {
	Pool string `json:"pool,omitempty"`
	// User is the tenant's one Proxmox user, which holds all its tokens,
	// for a tenant made before decision 0030. A newer tenant has a user per
	// token instead (decision 0030, point 6), named in tokens, and no user
	// here.
	// +optional
	User             string `json:"user,omitempty"`
	Vnet             string `json:"vnet,omitempty"`
	BootstrapStorage string `json:"bootstrapStorage,omitempty"`
	VMIDRange        *Range `json:"vmidRange,omitempty"`
	MachineVMIDs     *Range `json:"machineVMIDs,omitempty"`
	ControllerVMIDs  *Range `json:"controllerVMIDs,omitempty"`
	// VolumeStorages and VolumeNodes are where kurnik looks for the tenant's
	// volumes: every storage the tenant has or had, and every node of its
	// environment, until they were read and hold none.
	// +optional
	VolumeStorages []string `json:"volumeStorages,omitempty"`
	// +optional
	VolumeNodes []string `json:"volumeNodes,omitempty"`
	// HeldControllerVMIDs are controller VMIDs without a cluster that no new
	// cluster gets, because Proxmox has a VM or volumes there.
	// +optional
	HeldControllerVMIDs []int `json:"heldControllerVMIDs,omitempty"`
	// Tokens are the tenant's Proxmox tokens, one per component.
	// +optional
	Tokens []TenantToken `json:"tokens,omitempty"`
}

// TenantToken is one component's Proxmox token. The secret is never here.
type TenantToken struct {
	// Component: capmox, csi or ccm.
	Component string `json:"component"`
	// ID of the token on Proxmox, user@pve!name.
	ID string `json:"id"`
	// CreationTime of the token; it is replaced before tokenMaxAgeDays.
	CreationTime metav1.Time `json:"creationTime"`
	// Previous names the token this one replaces while consumers still
	// move to it; empty when no rotation is under way.
	// +optional
	Previous string `json:"previous,omitempty"`
}

// TenantClusterStatus is one cluster of the tenant (console contract, C2).
type TenantClusterStatus struct {
	Name string `json:"name"`
	// Class the cluster names.
	// +optional
	Class string `json:"class,omitempty"`
	// NewerClass is the newest installed release of the cluster's class;
	// empty when the cluster has it, and when the class has no releases or is
	// not installed.
	// +optional
	NewerClass string `json:"newerClass,omitempty"`
	// +optional
	ControllerVMID int `json:"controllerVMID,omitempty"`
	// Granted is true once the cluster's quota is reserved and it may start.
	Granted bool `json:"granted"`
	// Reserved is what the cluster takes from the quota; set when granted.
	// +optional
	Reserved *Quota `json:"reserved,omitempty"`
	// Reason of the cluster's pending refusal, granted or not; empty when
	// none is pending.
	// +optional
	Reason string `json:"reason,omitempty"`
	// Message of the pending refusal, for people.
	// +optional
	Message string `json:"message,omitempty"`
}

// TenantUsage is what the tenant takes from its quota (console contract, C1).
type TenantUsage struct {
	// Reserved is the sum of what the tenant's granted clusters reserve, the
	// number admission decides with.
	Reserved Quota `json:"reserved"`
	// Measured is what exists on Proxmox for the tenant: vCPUs and memory of
	// the VMs in its pool, and the size of the volumes in its VMID range on
	// its storages (spec 3.3, item 5).
	// +optional
	Measured *MeasuredUsage `json:"measured,omitempty"`
	// FormerStoragesGiB is what volumes take on storages that the tenant had
	// and has no longer. It counts against the quota.
	// +optional
	FormerStoragesGiB int `json:"formerStoragesGiB,omitempty"`
	// RetainedVolumesGiB is the share of the tenant's RetainedVolumes, those
	// that another cluster has now included. Measured counts them too, as long
	// as their disks are there.
	// +optional
	RetainedVolumesGiB int `json:"retainedVolumesGiB,omitempty"`
	// MeasuredTime is when Measured was read.
	// +optional
	MeasuredTime *metav1.Time `json:"measuredTime,omitempty"`
}

// MeasuredUsage is what runs on Proxmox, in the units of the quota.
type MeasuredUsage struct {
	VCPUs     int `json:"vcpus"`
	MemoryGiB int `json:"memoryGiB"`
	DiskGiB   int `json:"diskGiB"`
}

// TenantStatus is what the operator made and measured.
type TenantStatus struct {
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// +optional
	Proxmox TenantProxmoxStatus `json:"proxmox,omitempty"`
	// +optional
	Clusters []TenantClusterStatus `json:"clusters,omitempty"`
	// +optional
	Usage *TenantUsage `json:"usage,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Namespace",type=string,JSONPath=`.status.namespace`
// +kubebuilder:printcolumn:name="Pool",type=string,JSONPath=`.status.proxmox.pool`
// +kubebuilder:printcolumn:name="Vnet",type=string,JSONPath=`.status.proxmox.vnet`
// +kubebuilder:printcolumn:name="Reserved vCPUs",type=integer,JSONPath=`.status.usage.reserved.vcpus`,description="vCPUs reserved by granted clusters"
// +kubebuilder:printcolumn:name="Quota vCPUs",type=integer,JSONPath=`.spec.quota.vcpus`,description="vCPU quota"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Tenant is a slice of a Proxmox environment with its own pool, tokens,
// VMID range, network and quota.
type Tenant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TenantSpec   `json:"spec"`
	Status TenantStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// TenantList contains a list of Tenant.
type TenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Tenant `json:"items"`
}

func init() {
	knownTypes = append(knownTypes, &Tenant{}, &TenantList{})
}
