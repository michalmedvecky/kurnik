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
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
)

// AnnotationDeleteRetained is on a Cluster whose owner agrees that deleting it
// also deletes the volumes with reclaim policy Retain.
const AnnotationDeleteRetained = "kurnik.run/allow-delete-with-retained-volumes"

// RetainedVolumes returns the disks on Proxmox that go with the cluster (see
// cleanup) although a PersistentVolume of the cluster says Retain. The answer
// is the cluster's own, so an error means that nobody knows.
func RetainedVolumes(ctx context.Context, r client.Reader, c *unstructured.Unstructured) ([]string, error) {
	vmid := c.GetAnnotations()[AnnotationControllerVMID]
	if vmid == "" || vmid == "0" {
		return nil, nil // never granted: it has no volumes
	}
	if _, restoring := c.GetAnnotations()[AnnotationEtcdRestore]; !initialised(c) && !restoring {
		return nil, nil // its API never answered, so nobody made a volume
	}
	config, err := workloadConfig(ctx, r, c)
	if err != nil {
		return nil, err
	}
	handles, err := etcdsnapshot.RetainedVolumes(ctx, config, csiDriver)
	if err != nil {
		return nil, fmt.Errorf("listing the cluster's PersistentVolumes: %w", err)
	}
	var disks []string
	for _, h := range handles {
		// The handle is region/zone/storage/disk. Volumes of other
		// clusters, which only a hand-written PersistentVolume names, stay.
		if disk := h[strings.LastIndex(h, "/")+1:]; strings.HasPrefix(disk, "vm-"+vmid+"-") {
			disks = append(disks, disk)
		}
	}
	return disks, nil
}
