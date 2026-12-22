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

package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// RestoreSecretSuffix and the cluster's name name the Secret whose script
	// runs on a control-plane node before kubeadm (the patch etcd-restore of
	// the cluster classes). Only the operator writes it; tenants have no
	// access to Secrets.
	RestoreSecretSuffix = "-etcd-restore"
	// AnnotationClassRestores is on a ClusterClass that has the patch.
	AnnotationClassRestores = "kurnik.run/etcd-restore"
	keyRestoreScript        = "script"
	noRestore               = "#!/bin/bash\n# No restore of etcd is under way.\nexit 0\n"
)

// ensureRestoreScript makes the Secret with a script that does nothing. A
// node of a class with the patch gets no bootstrap data without the Secret,
// so it has to be there before the cluster's first node.
func (r *ClusterReconciler) ensureRestoreScript(ctx context.Context, c *unstructured.Unstructured) error {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + RestoreSecretSuffix,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: gvkCluster.GroupVersion().String(), Kind: kindCluster,
			Name: c.GetName(), UID: c.GetUID()}}}, Data: map[string][]byte{keyRestoreScript: []byte(noRestore)}}
	return client.IgnoreAlreadyExists(r.Create(ctx, s))
}
