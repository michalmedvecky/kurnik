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

package volumeguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A volume guard does not delete volumes: deleting one needs Datastore.Allocate
// on the whole storage, which on a shared storage reaches every tenant's
// disks. It asks kurnik's operator instead, with a ConfigMap in the tenant
// namespace, and the operator deletes the volume with the platform token
// after checking it is the tenant's and no VM uses it.
const (
	// LabelVolumeDelete marks a ConfigMap that asks for a volume's deletion;
	// its value is the cluster whose guard asked.
	LabelVolumeDelete = "kurnik.run/volume-delete"
	// KeyVolumeID holds the CSI volume ID to delete.
	KeyVolumeID = "volumeID"
	// KeyClusterUID holds the UID of the Cluster whose guard asked.
	KeyClusterUID = "clusterUID"
	// AnnotationRefused says why the operator does not delete the volume.
	AnnotationRefused = "kurnik.run/refused"
)

// DeletionName names the ConfigMap that asks for the deletion of a volume.
// It is named after the Proxmox volume, storage:disk, so that IDs that
// differ only in region or zone make one request, not one each.
func DeletionName(id string) string {
	sum := sha256.Sum256([]byte(volID(id)))
	return "kurnik-volume-delete-" + hex.EncodeToString(sum[:8])
}

// DiskOwner is the VMID a volume ID's disk is named after, or 0 if the ID
// is not one of a disk the CSI plugin created.
func DiskOwner(id string) int {
	parts := strings.SplitN(id, "/", 4)
	if len(parts) != 4 || strings.Contains(parts[3], "..") {
		return 0
	}
	m := reDisk.FindStringSubmatch(parts[3])
	if m == nil || (m[1] != "" && m[1] != m[2]) {
		return 0
	}
	n, _ := strconv.Atoi(m[2])
	return n
}

// Deletions asks kurnik's operator to delete volumes.
type Deletions struct {
	// K8s may get and create ConfigMaps in Namespace, the tenant namespace.
	K8s       client.Client
	Namespace string
	// Cluster is the cluster whose guard this is.
	Cluster string
	// ClusterUID tells it from another cluster of that name.
	ClusterUID string
	// Nodes are the environment's nodes: a zone in a volume ID must be one.
	Nodes []string
	// Exists reports whether a volume is on Proxmox.
	Exists func(ctx context.Context, id string) (bool, error)
}

// Delete returns nil once the volume is gone. Until then it asks for the
// deletion and returns Unavailable, so that the CSI provisioner calls again.
func (d *Deletions) Delete(ctx context.Context, id string) error {
	parts := strings.SplitN(id, "/", 4)
	if len(parts) != 4 {
		return status.Errorf(codes.InvalidArgument, "%q is not a volume ID of the form region/zone/storage/disk", id)
	}
	if zone := parts[1]; zone != "" && !slices.Contains(d.Nodes, zone) {
		return status.Errorf(codes.InvalidArgument, "volume %s names zone %q, which is not one of the environment's "+
			"nodes %v; kurnik's volume guard does not ask to delete it. Correct the PersistentVolume's volumeHandle", id, zone, d.Nodes)
	}
	ok, err := d.Exists(ctx, id)
	if err != nil {
		return status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read the volume on Proxmox: %v", err)
	}
	if !ok {
		return nil
	}
	name := DeletionName(id)
	var cm corev1.ConfigMap
	err = d.K8s.Get(ctx, client.ObjectKey{Namespace: d.Namespace, Name: name}, &cm)
	switch {
	case apierrors.IsNotFound(err):
		cm = corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace, Name: name,
				Labels: map[string]string{LabelVolumeDelete: d.Cluster}},
			Data: map[string]string{KeyVolumeID: id, KeyClusterUID: d.ClusterUID},
		}
		if err := d.K8s.Create(ctx, &cm); err != nil && !apierrors.IsAlreadyExists(err) {
			return status.Errorf(codes.Unavailable, "kurnik's volume guard cannot ask for the deletion of %s: %v", id, err)
		}
	case err != nil:
		return status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read the deletion of %s: %v", id, err)
	case cm.Annotations[AnnotationRefused] != "":
		return status.Errorf(codes.FailedPrecondition, "kurnik does not delete volume %s: %s",
			id, cm.Annotations[AnnotationRefused])
	}
	return status.Errorf(codes.Unavailable, "kurnik deletes volume %s; the call is repeated until it is gone", id)
}

// Exists reports whether a volume of the tenant is on Proxmox now.
func (q *Quota) Exists(ctx context.Context, id string) (bool, error) {
	volumes, err := q.volumes(ctx)
	if err != nil {
		return false, err
	}
	_, ok := volumes[volID(id)]
	return ok, nil
}
