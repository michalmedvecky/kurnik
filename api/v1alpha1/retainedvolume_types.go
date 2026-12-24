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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// RetainedVolumeSpec is what the tenant's owner says about the volume.
type RetainedVolumeSpec struct {
	// clusterName is the Cluster of this namespace that may use the volume;
	// empty for none. kurnik makes a PersistentVolume for it there. When the
	// name changes, the volume is first detached from the cluster it was in.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?)?$`
	ClusterName string `json:"clusterName,omitempty"`
}

// RetainedVolumeStatus says what the volume is. Only the operator writes it.
type RetainedVolumeStatus struct {
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// fromClusterName is the Cluster the volume was made in.
	// +optional
	FromClusterName string `json:"fromClusterName,omitempty"`
	// fromClusterUID tells that Cluster from a later one of the same name.
	// +optional
	FromClusterUID types.UID `json:"fromClusterUID,omitempty"`
	// volumeID is the disk's name on Proxmox, storage:disk.
	// +optional
	VolumeID string `json:"volumeID,omitempty"`
	// proxmoxNode holds the disk of a node-local storage; empty for a
	// shared one.
	// +optional
	ProxmoxNode string `json:"proxmoxNode,omitempty"`
	// sizeGiB is what the volume takes from the tenant's quota.
	// +optional
	SizeGiB int `json:"sizeGiB,omitempty"`
	// claimNamespace and claimName are of the claim that used the volume in
	// its cluster; empty when that is not known.
	// +optional
	ClaimNamespace string `json:"claimNamespace,omitempty"`
	// +optional
	ClaimName string `json:"claimName,omitempty"`
	// clusterName and clusterUID are of the Cluster that has the volume now.
	// Only its pods can use it.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
	// clusterUID tells that Cluster from a later one of the same name.
	// +optional
	ClusterUID types.UID `json:"clusterUID,omitempty"`
	// takenGeneration is the generation of the object with which that Cluster,
	// or the last one, got the volume. A later Cluster of the same name does
	// not get it with the same one.
	// +optional
	TakenGeneration int64 `json:"takenGeneration,omitempty"`
	// releasingSince is set while the volume leaves the Cluster that has it:
	// no pod can start to use it any more.
	// +optional
	ReleasingSince *metav1.Time `json:"releasingSince,omitempty"`
	// persistentVolume is what else the volume's PersistentVolume said.
	// +optional
	PersistentVolume *RetainedPersistentVolume `json:"persistentVolume,omitempty"`
}

// RetainedPersistentVolume is taken from the PersistentVolume that the volume
// had in its cluster. It is the cluster's text, which kurnik did not check.
type RetainedPersistentVolume struct {
	// +optional
	Name string `json:"name,omitempty"`
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`
	// +optional
	AccessModes []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
	// +optional
	VolumeMode *corev1.PersistentVolumeMode `json:"volumeMode,omitempty"`
	// +optional
	MountOptions []string `json:"mountOptions,omitempty"`
	// +optional
	FSType string `json:"fsType,omitempty"`
	// +optional
	Attributes map[string]string `json:"attributes,omitempty"`
	// nodeStageSecret and nodeExpandSecret name the Secrets with the
	// passphrase of an encrypted volume. kurnik does not keep the passphrase.
	// +optional
	NodeStageSecret *corev1.SecretReference `json:"nodeStageSecret,omitempty"`
	// +optional
	NodeExpandSecret *corev1.SecretReference `json:"nodeExpandSecret,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="From",type=string,JSONPath=`.status.fromClusterName`
// +kubebuilder:printcolumn:name="Claim namespace",type=string,JSONPath=`.status.claimNamespace`
// +kubebuilder:printcolumn:name="Claim",type=string,JSONPath=`.status.claimName`
// +kubebuilder:printcolumn:name="GiB",type=integer,JSONPath=`.status.sizeGiB`
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.status.clusterName`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// RetainedVolume is a disk on Proxmox that outlived the cluster it was made in
// (decision 0045), and that another cluster of the tenant may use. The operator
// makes the objects. Deleting one deletes the
// disk with its data. It counts against the tenant's quota until then, and the
// cluster's controller VMID stays taken.
type RetainedVolume struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RetainedVolumeSpec   `json:"spec,omitempty"`
	Status RetainedVolumeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RetainedVolumeList contains a list of RetainedVolume.
type RetainedVolumeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []RetainedVolume `json:"items"`
}

func init() {
	knownTypes = append(knownTypes, &RetainedVolume{}, &RetainedVolumeList{})
}
