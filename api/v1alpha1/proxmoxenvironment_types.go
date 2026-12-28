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

// Endpoint says how to reach the Proxmox API.
type Endpoint struct {
	// urls of members of one Proxmox VE cluster, e.g. https://pve1.example.com:8006.
	// +kubebuilder:validation:MinItems=1
	URLs []string `json:"urls"`
	// caBundle is the CA of the API's certificate, PEM; empty means the system
	// trust store. For a Proxmox cluster with its own certificates it is
	// /etc/pve/pve-root-ca.pem on any node.
	// +optional
	CABundle string `json:"caBundle,omitempty"`
	// insecureSkipVerify skips TLS verification, when caBundle is empty. For
	// test systems only: whoever controls the network to Proxmox can read
	// the tokens. PoC field, not in the API contract.
	// +optional
	InsecureSkipVerify bool `json:"insecureSkipVerify,omitempty"`
}

// Range is an inclusive range of integers.
type Range struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// EnvironmentNetwork is where tenant networks are made.
type EnvironmentNetwork struct {
	// zone is the SDN zone in which tenant vnets are created.
	Zone string `json:"zone"`
	// dnsServers given to nodes by default.
	// +kubebuilder:validation:MinItems=1
	DNSServers []string `json:"dnsServers"`
	// reservedCIDRs: networks tenant networks must not overlap.
	// +optional
	ReservedCIDRs []string `json:"reservedCIDRs,omitempty"`
}

// ProxmoxEnvironmentSpec is one Proxmox VE cluster.
type ProxmoxEnvironmentSpec struct {
	Endpoint Endpoint `json:"endpoint"`
	// credentialsRef names a Secret in kurnik-system with keys token and secret:
	// the platform token.
	CredentialsRef LocalRef `json:"credentialsRef"`
	// nodes kurnik may place machines on; empty means all.
	// +optional
	Nodes []string `json:"nodes,omitempty"`
	// templatePool holds the node image templates.
	TemplatePool string `json:"templatePool"`
	// storage IDs that tenants may be granted.
	// +kubebuilder:validation:MinItems=1
	Storage []string `json:"storage"`
	// bootstrapStorageRoot is the directory on every node under which kurnik
	// init creates the installation's bootstrap storages, one of which each
	// tenant is given (finding of S3a: CAPMOX uploads to the first ISO storage
	// its token can see; decision 0030, point 7).
	// +kubebuilder:default="/var/lib/vz/kurnik"
	BootstrapStorageRoot string             `json:"bootstrapStorageRoot,omitempty"`
	Network              EnvironmentNetwork `json:"network"`
	// vmidRange: tenant VMID ranges are cut from this.
	VMIDRange Range `json:"vmidRange"`
	// vmidsPerTenant is the size of each tenant's VMID range.
	// +kubebuilder:default=100
	VMIDsPerTenant int `json:"vmidsPerTenant,omitempty"`
	// hostAccess is the traffic that tenant VMs may still send to the Proxmox
	// hosts. Every other packet from a tenant VM to a host address is dropped
	// (decision 0029). Empty by default.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +listType=atomic
	HostAccess []HostAccess `json:"hostAccess,omitempty"`
}

// HostAccess lets tenant VMs reach the Proxmox hosts with one protocol.
// +kubebuilder:validation:XValidation:rule="!(self.protocol in ['icmp', 'icmpv6']) || !has(self.ports)",message="icmp and icmpv6 have no ports"
type HostAccess struct {
	// protocol: icmp is IPv4 only, icmpv6 is IPv6.
	// +kubebuilder:validation:Enum=tcp;udp;icmp;icmpv6
	Protocol string `json:"protocol"`
	// ports on the hosts; empty means every port. Proxmox takes at most 15.
	// +optional
	// +kubebuilder:validation:MaxItems=15
	// +kubebuilder:validation:items:Minimum=1
	// +kubebuilder:validation:items:Maximum=65535
	// +listType=atomic
	Ports []int32 `json:"ports,omitempty"`
}

// LocalRef names an object in a known namespace.
type LocalRef struct {
	Name string `json:"name"`
}

// ProxmoxEnvironmentStatus is what the operator saw.
type ProxmoxEnvironmentStatus struct {
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// +optional
	ProxmoxVersion string `json:"proxmoxVersion,omitempty"`
	// +optional
	ProxmoxCluster string `json:"proxmoxCluster,omitempty"`
	// +optional
	Nodes []string `json:"nodes,omitempty"`
	// NodeResources is the capacity of each node and what this
	// installation's VMs take of it (console contract, C3). For platform
	// administrators; it names no tenant.
	// +optional
	NodeResources []NodeResources `json:"nodeResources,omitempty"`
	// hostAddresses are the addresses of the Proxmox hosts and of the API
	// endpoints, as networks of one address. Nothing that a tenant names may
	// reach them.
	// +optional
	HostAddresses []string `json:"hostAddresses,omitempty"`
}

// NodeResources is one Proxmox node's capacity and allocation.
type NodeResources struct {
	Name   string `json:"name"`
	Online bool   `json:"online"`
	VCPUs  int    `json:"vcpus"`
	// MemoryGiB is rounded down.
	MemoryGiB int `json:"memoryGiB"`
	// AllocatedVCPUs and AllocatedMemoryGiB sum the VMs of this installation
	// on the node, running or not, templates excluded.
	AllocatedVCPUs     int `json:"allocatedVCPUs"`
	AllocatedMemoryGiB int `json:"allocatedMemoryGiB"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=pxenv
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.status.proxmoxVersion`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ProxmoxEnvironment is one Proxmox VE cluster that kurnik places clusters on.
type ProxmoxEnvironment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ProxmoxEnvironmentSpec   `json:"spec"`
	Status ProxmoxEnvironmentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ProxmoxEnvironmentList contains a list of ProxmoxEnvironment.
type ProxmoxEnvironmentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProxmoxEnvironment `json:"items"`
}

func init() {
	knownTypes = append(knownTypes, &ProxmoxEnvironment{}, &ProxmoxEnvironmentList{})
}
