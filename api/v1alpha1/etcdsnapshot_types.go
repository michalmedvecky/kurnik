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

// EtcdSnapshotSpec describes a stored snapshot. Only the operator writes it.
type EtcdSnapshotSpec struct {
	// clusterName is the Cluster the snapshot is of.
	ClusterName string `json:"clusterName"`
	// clusterUID tells that Cluster from another of the same name. Only the
	// Cluster with this UID can be restored from the snapshot.
	ClusterUID string `json:"clusterUID"`
	// time is when the snapshot was taken.
	Time metav1.Time `json:"time"`
	// reason: scheduled, before-<version or class release> or before-restore.
	Reason string `json:"reason"`
	// kubernetesVersion of the cluster's control plane at that time.
	KubernetesVersion string `json:"kubernetesVersion"`
	// class is the class release the cluster was on.
	Class string `json:"class"`
	// sizeBytes is what the snapshot takes from the tenant's quota:
	// compressed and encrypted.
	SizeBytes int64 `json:"sizeBytes"`
	// expires is set once the Cluster is gone: the snapshot is deleted then.
	// +optional
	Expires *metav1.Time `json:"expires,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.spec.clusterName`
// +kubebuilder:printcolumn:name="Time",type=string,JSONPath=`.spec.time`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.spec.reason`
// +kubebuilder:printcolumn:name="Kubernetes",type=string,JSONPath=`.spec.kubernetesVersion`
// +kubebuilder:printcolumn:name="Class",type=string,JSONPath=`.spec.class`
// +kubebuilder:printcolumn:name="Bytes",type=integer,JSONPath=`.spec.sizeBytes`
// +kubebuilder:printcolumn:name="Expires",type=string,JSONPath=`.spec.expires`,priority=1

// EtcdSnapshot is one stored snapshot of a cluster's etcd (decision 0039).
// The operator makes the objects from what is in the store and keeps them in
// step with it; a change or deletion of one changes nothing in the store.
type EtcdSnapshot struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec EtcdSnapshotSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// EtcdSnapshotList contains a list of EtcdSnapshot.
type EtcdSnapshotList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []EtcdSnapshot `json:"items"`
}

func init() {
	knownTypes = append(knownTypes, &EtcdSnapshot{}, &EtcdSnapshotList{})
}
