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

package etcdsnapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
)

// What a restore reads and deletes in the cluster it has restored, with the
// same care as for a snapshot.

const (
	// maxNodeList bounds the metadata of all nodes, about 3 KiB each, and
	// maxVolumeList the PersistentVolumes, about 2 KiB each.
	maxNodeList   = 8 << 20
	maxVolumeList = 16 << 20

	// maxItems bounds a list's length: an empty item takes 3 bytes in the
	// answer and many more in memory.
	maxItems = 10000

	onlyMetadata = "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1"
)

// items is a list of at most maxItems.
type items[T any] []T

func (l *items[T]) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return errors.New("not a list")
	}
	for d.More() {
		var item T
		if err := d.Decode(&item); err != nil {
			return err
		}
		if *l = append(*l, item); len(*l) > maxItems {
			return errors.New("too many items")
		}
	}
	return nil
}

// Node is what a Node's metadata says of the Machine it was made for. Cluster
// API writes these annotations.
type Node struct {
	Name        string    `json:"name"`
	UID         types.UID `json:"uid"`
	Annotations struct {
		Cluster   string `json:"cluster.x-k8s.io/cluster-name"`
		Namespace string `json:"cluster.x-k8s.io/cluster-namespace"`
		Machine   string `json:"cluster.x-k8s.io/machine"`
	} `json:"annotations"`
}

// Ready asks the API server whether it is ready, which it is only with etcd.
func Ready(ctx context.Context, config *rest.Config) error {
	a, err := newAPIServer(config)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	resp, err := a.ask(ctx, http.MethodGet, nil, http.StatusOK, nil, "readyz")
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Nodes lists the cluster's Nodes.
func Nodes(ctx context.Context, config *rest.Config) ([]Node, error) {
	a, err := newAPIServer(config)
	if err != nil {
		return nil, err
	}
	var list struct {
		Items items[struct {
			Metadata Node `json:"metadata"`
		}] `json:"items"`
	}
	if err := a.list(ctx, nil, onlyMetadata, maxNodeList, &list, "api/v1/nodes"); err != nil {
		return nil, err
	}
	nodes := make([]Node, 0, len(list.Items))
	for _, i := range list.Items {
		nodes = append(nodes, i.Metadata)
	}
	return nodes, nil
}

// DeleteNode deletes a Node, unless another has its name by now.
func DeleteNode(ctx context.Context, config *rest.Config, n Node) error {
	if errs := validation.IsDNS1123Subdomain(n.Name); len(errs) > 0 {
		return errors.New("the name of a node is not valid")
	}
	a, err := newAPIServer(config)
	if err != nil {
		return err
	}
	body, err := json.Marshal(metav1.DeleteOptions{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "DeleteOptions"},
		Preconditions: &metav1.Preconditions{UID: &n.UID}})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	resp, err := a.send(ctx, http.MethodDelete, nil, bytes.NewReader(body), http.StatusOK,
		http.Header{"Content-Type": {typeJSON}, headerAccept: {typeJSON}}, "api/v1/nodes", n.Name)
	if err != nil {
		if errors.Is(err, statusError(http.StatusNotFound)) || errors.Is(err, statusError(http.StatusConflict)) {
			return nil
		}
		return fmt.Errorf("deleting node %s: %w", n.Name, err)
	}
	return resp.Body.Close()
}

// Volumes lists the volumes that the cluster's PersistentVolumes name for a
// CSI driver.
func Volumes(ctx context.Context, config *rest.Config, driver string) ([]string, error) {
	a, err := newAPIServer(config)
	if err != nil {
		return nil, err
	}
	var list volumeList
	if err := a.list(ctx, nil, typeJSON, maxVolumeList, &list, volumesPath); err != nil {
		return nil, err
	}
	var out []string
	for _, i := range list.Items {
		if i.Spec.CSI.Driver == driver {
			out = append(out, i.Spec.CSI.VolumeHandle)
		}
	}
	return out, nil
}

const (
	volumesPath = "api/v1/persistentvolumes"

	// A page of PersistentVolumes takes about 100 KiB, and maxPages of them
	// hold more than a cluster can attach.
	pageLength    = 50
	maxVolumePage = 1 << 20
	maxPages      = 200
	// maxDiskName is what is kept of a name; Proxmox has none that long.
	maxDiskName = 200
)

// volumeList is what matters here of a PersistentVolumeList.
type volumeList struct {
	Items items[struct {
		Spec struct {
			CSI struct {
				Driver       string `json:"driver"`
				VolumeHandle string `json:"volumeHandle"`
			} `json:"csi"`
		} `json:"spec"`
	}] `json:"items"`
}

// PersistentVolume is what matters here of a PersistentVolume. It leaves out
// what is costly to parse: a quantity with a large exponent takes minutes, and
// no context stops that.
type PersistentVolume struct {
	Metadata struct {
		Name              string  `json:"name"`
		DeletionTimestamp *string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		ReclaimPolicy corev1.PersistentVolumeReclaimPolicy `json:"persistentVolumeReclaimPolicy"`
		ClaimRef      struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"claimRef"`
		StorageClassName string                              `json:"storageClassName"`
		AccessModes      []corev1.PersistentVolumeAccessMode `json:"accessModes"`
		VolumeMode       *corev1.PersistentVolumeMode        `json:"volumeMode"`
		MountOptions     []string                            `json:"mountOptions"`
		CSI              struct {
			Driver              string                  `json:"driver"`
			VolumeHandle        string                  `json:"volumeHandle"`
			FSType              string                  `json:"fsType"`
			VolumeAttributes    map[string]string       `json:"volumeAttributes"`
			NodeStageSecretRef  *corev1.SecretReference `json:"nodeStageSecretRef"`
			NodeExpandSecretRef *corev1.SecretReference `json:"nodeExpandSecretRef"`
		} `json:"csi"`
	} `json:"spec"`
}

// EachVolume calls f with every PersistentVolume of a CSI driver until f
// returns false. A tenant decides how often this is asked and what is in the
// answer, so it reads page by page; f copies what it keeps.
func EachVolume(ctx context.Context, config *rest.Config, driver string, f func(*PersistentVolume) bool) error {
	a, err := newAPIServer(config)
	if err != nil {
		return err
	}
	query := url.Values{"limit": {strconv.Itoa(pageLength)}}
	for range maxPages {
		var list struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items items[PersistentVolume] `json:"items"`
		}
		if err := a.list(ctx, query, typeJSON, maxVolumePage, &list, volumesPath); err != nil {
			return err
		}
		for i := range list.Items {
			if v := &list.Items[i]; v.Spec.CSI.Driver == driver && !f(v) {
				return nil
			}
		}
		if list.Metadata.Continue == "" {
			return nil
		}
		query.Set("continue", list.Metadata.Continue)
	}
	return errors.New("the cluster has too many PersistentVolumes")
}

// ErrNameTaken is returned when the cluster has another object of the name.
var ErrNameTaken = errors.New("the cluster has another object of this name")

// CreateVolume makes a PersistentVolume.
func CreateVolume(ctx context.Context, config *rest.Config, v *corev1.PersistentVolume) error {
	a, err := newAPIServer(config)
	if err != nil {
		return err
	}
	v.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolume"}
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	resp, err := a.send(ctx, http.MethodPost, nil, bytes.NewReader(body), http.StatusCreated,
		http.Header{"Content-Type": {typeJSON}, headerAccept: {typeJSON}}, volumesPath)
	if errors.Is(err, statusError(http.StatusConflict)) {
		return ErrNameTaken
	} else if err != nil {
		return fmt.Errorf("creating PersistentVolume %s: %w", v.Name, err)
	}
	return resp.Body.Close()
}

// RetainedDisks returns the disks that PersistentVolumes with reclaim policy
// Retain name for a CSI driver, if wanted says so of the volume handle, and at
// most most of them, each cut to maxDiskName.
func RetainedDisks(ctx context.Context, config *rest.Config, driver string, wanted func(handle string) bool, most int) ([]string, error) {
	var disks []string
	err := EachVolume(ctx, config, driver, func(v *PersistentVolume) bool {
		// The handle is region/zone/storage/disk.
		handle := v.Spec.CSI.VolumeHandle
		disk := handle[strings.LastIndex(handle, "/")+1:]
		if v.Spec.ReclaimPolicy != corev1.PersistentVolumeReclaimRetain || !wanted(handle) {
			return true
		}
		// A copy, or the whole handle stays in memory.
		disks = append(disks, strings.Clone(disk[:min(len(disk), maxDiskName)]))
		return len(disks) < most
	})
	if err != nil {
		return nil, err
	}
	return disks, nil
}
