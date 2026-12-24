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
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

const (
	// policiesTime is how long a cluster that is being deleted is asked for
	// the reclaim policies of its volumes; policiesTimeNoMachines is the same
	// once it has no machine left, when its API is most likely gone.
	policiesTime           = 5 * time.Minute
	policiesTimeNoMachines = time.Minute
	policiesRetry          = 5 * time.Second
	// policiesTurn is how long a cluster waits for its turn among the
	// tenant's others, and policiesGiveUp when the cleanup goes on without a
	// stored answer, so that nothing holds a Cluster forever.
	policiesTurn   = 2 * policiesTime
	policiesGiveUp = 3 * policiesTime
	// policiesAnswer bounds one reading of all volumes.
	policiesAnswer = time.Minute

	// maxPolicyDetails is what is kept of one PersistentVolume, and
	// maxPolicies of all: a Secret takes 1 MiB.
	maxPolicyDetails = 4 << 10
	maxPolicies      = 900 << 10

	keyPolicies = "policies.json"

	tooMany = "the cluster has more volumes than kurnik can keep in mind"
)

// VolumePolicies is what a cluster said about its volumes after its deletion
// was requested (decision 0045). Only this decides which of its disks may be
// deleted with it.
type VolumePolicies struct {
	// Answered is false when the cluster's API did not say; Why tells the
	// reason. Then nothing is known of any disk.
	Answered bool   `json:"answered"`
	Why      string `json:"why,omitempty"`
	// ClusterUID and Asked name the Cluster and its deletion that this belongs
	// to: a Cluster that was moved could have an answer of another time.
	ClusterUID types.UID   `json:"clusterUID"`
	Asked      metav1.Time `json:"asked"`
	// Disks has the cluster's own disks that a PersistentVolume names, by
	// their volume ID on Proxmox, storage:disk.
	Disks map[string]DiskPolicy `json:"disks,omitempty"`
}

// DiskPolicy is what the PersistentVolumes of one disk say.
type DiskPolicy struct {
	// Delete is true when every PersistentVolume that names the disk has
	// reclaim policy Delete.
	Delete bool `json:"delete,omitempty"`
	// Volume is what it takes to make a PersistentVolume for the disk again.
	// It is the tenant's text. It is missing for a disk to delete, and for a
	// PersistentVolume too large to keep.
	Volume *VolumeDetails `json:"volume,omitempty"`
}

// VolumeDetails describes a PersistentVolume apart from its disk.
type VolumeDetails struct {
	Name             string                              `json:"name"`
	ClaimNamespace   string                              `json:"claimNamespace,omitempty"`
	ClaimName        string                              `json:"claimName,omitempty"`
	StorageClassName string                              `json:"storageClassName,omitempty"`
	AccessModes      []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
	VolumeMode       *corev1.PersistentVolumeMode        `json:"volumeMode,omitempty"`
	MountOptions     []string                            `json:"mountOptions,omitempty"`
	FSType           string                              `json:"fsType,omitempty"`
	Attributes       map[string]string                   `json:"attributes,omitempty"`
	NodeStageSecret  *corev1.SecretReference             `json:"nodeStageSecret,omitempty"`
	NodeExpandSecret *corev1.SecretReference             `json:"nodeExpandSecret,omitempty"`
}

// volumePoliciesName is the Secret with a cluster's VolumePolicies. A Secret,
// because neither a tenant's owners nor its volume guards can write one. It has
// no owner reference: with a foreground deletion the garbage collector would
// take it before the cleanup reads it. The cleanup removes it.
func volumePoliciesName(cluster string) string { return cluster + "-volume-policies" }

// readVolumePolicies returns the stored VolumePolicies of this deletion of
// this very Cluster, nil when there are none yet.
func readVolumePolicies(ctx context.Context, r client.Reader, c *unstructured.Unstructured) (*VolumePolicies, error) {
	var s corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: volumePoliciesName(c.GetName())}, &s)
	if err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	var p VolumePolicies
	if err := json.Unmarshal(s.Data[keyPolicies], &p); err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", s.Name, err)
	}
	if d := c.GetDeletionTimestamp(); d == nil || !d.Equal(&p.Asked) || p.ClusterUID != c.GetUID() {
		return nil, nil
	}
	return &p, nil
}

// settledPolicies is readVolumePolicies for the cleanup: in the end it
// returns an answer, if only that nothing is known. In a namespace that is
// being deleted nothing can be stored, and what was is removed.
func (r *ClusterControllersReconciler) settledPolicies(ctx context.Context, c *unstructured.Unstructured) (*VolumePolicies, error) {
	p, err := readVolumePolicies(ctx, r.Client, c)
	if p != nil || err != nil {
		return p, err
	}
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: c.GetNamespace()}, &ns); err != nil {
		return nil, err
	}
	switch {
	case !ns.DeletionTimestamp.IsZero():
		p = &VolumePolicies{Why: "the namespace is being deleted"}
	case time.Since(c.GetDeletionTimestamp().Time) > policiesGiveUp:
		p = &VolumePolicies{Why: "the answer could not be stored"}
	default:
		return nil, nil
	}
	r.event(c, "VolumePoliciesUnknown", unknownPolicies(p))
	return p, nil
}

// VolumePolicyReconciler reads the reclaim policies of a cluster's volumes as
// soon as the Cluster is marked for deletion, while its API still answers, and
// stores them for the cleanup. It is a controller of its own, because a
// cluster that answers slowly must not hold up the others.
type VolumePolicyReconciler struct {
	client.Client
	// Volumes gives the turns: it bounds how many clusters are asked at once.
	Volumes  *RetainedVolumes
	Recorder record.EventRecorder
	// Now is time.Now; tests replace it.
	Now func() time.Time
}

// Reconcile asks one cluster.
func (r *VolumePolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if c.GetDeletionTimestamp().IsZero() || !controllerutil.ContainsFinalizer(c, FinalizerVolumes) {
		return ctrl.Result{}, nil
	}
	if p, err := readVolumePolicies(ctx, r.Client, c); p != nil || err != nil {
		return ctrl.Result{}, err
	}
	p, err := r.ask(ctx, c)
	if err != nil {
		over, terr := r.timeOver(ctx, c, errors.Is(err, errBusy))
		if terr != nil {
			return ctrl.Result{}, terr
		}
		if !over {
			return ctrl.Result{RequeueAfter: policiesRetry}, nil
		}
		p = &VolumePolicies{Why: printable(brief(err))}
	}
	if err := r.store(ctx, c, p); err != nil {
		return ctrl.Result{}, err
	}
	if p.Answered {
		keep := 0
		for _, d := range p.Disks {
			if !d.Delete {
				keep++
			}
		}
		r.Recorder.Eventf(c, corev1.EventTypeNormal, "VolumePoliciesRead",
			"kurnik read the reclaim policies of this cluster's volumes: %d volumes, %d of them with Retain", len(p.Disks), keep)
	} else {
		r.Recorder.Event(c, corev1.EventTypeWarning, "VolumePoliciesUnknown", unknownPolicies(p))
	}
	return ctrl.Result{}, nil
}

func unknownPolicies(p *VolumePolicies) string {
	return "kurnik could not read the reclaim policies of this cluster's volumes: " + p.Why
}

// timeOver tells whether the cluster was asked for long enough, or, if busy,
// waited for its turn long enough.
func (r *VolumePolicyReconciler) timeOver(ctx context.Context, c *unstructured.Unstructured, busy bool) (bool, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	waited := now().Sub(c.GetDeletionTimestamp().Time)
	if busy {
		return waited >= policiesTurn, nil
	}
	if waited < policiesTimeNoMachines || waited >= policiesTime {
		return waited >= policiesTime, nil
	}
	machines, err := machinesOf(ctx, r.Client, c)
	return machines == 0, err
}

// machinesOf counts the cluster's Machines.
func machinesOf(ctx context.Context, r client.Reader, c *unstructured.Unstructured) (int, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkCluster.GroupVersion().WithKind("MachineList"))
	err := r.List(ctx, l, client.InNamespace(c.GetNamespace()), client.MatchingLabels{LabelClusterName: c.GetName()})
	return len(l.Items), err
}

// ask reads the policies from the cluster. An error is worth another try.
func (r *VolumePolicyReconciler) ask(ctx context.Context, c *unstructured.Unstructured) (*VolumePolicies, error) {
	vmid, _ := strconv.Atoi(c.GetAnnotations()[AnnotationControllerVMID])
	_, restoring := c.GetAnnotations()[AnnotationEtcdRestore]
	if vmid == 0 || (!initialised(c) && !restoring) {
		return &VolumePolicies{Why: "the cluster never had an API"}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, policiesAnswer)
	defer cancel()
	// A short wait: the workers are for all tenants.
	soon, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	done, err := r.Volumes.turn(soon, c.GetNamespace())
	if err != nil {
		return nil, err
	}
	defer done()
	config, err := workloadConfig(ctx, r.Volumes.Reader, c)
	if err != nil {
		return nil, err
	}
	p := &VolumePolicies{Answered: true, Disks: map[string]DiskPolicy{}}
	size := 0
	err = etcdsnapshot.EachVolume(ctx, config, csiDriver, func(v *etcdsnapshot.PersistentVolume) bool {
		handle := v.Spec.CSI.VolumeHandle
		if volumeguard.DiskOwner(handle) != vmid || len(handle) > maxPolicyDetails {
			return true // another cluster's, named by hand
		}
		parts := strings.SplitN(strings.Clone(handle), "/", 4)
		id := parts[2] + ":" + parts[3]
		d, seen := p.Disks[id]
		remove := v.Spec.ReclaimPolicy == corev1.PersistentVolumeReclaimDelete
		if d.Delete = remove && (d.Delete || !seen); !remove && d.Volume == nil {
			var n int
			d.Volume, n = volumeDetails(v)
			size += n
		}
		if !seen {
			size += len(id) + 50
		}
		p.Disks[id] = d
		return size <= maxPolicies
	})
	if err != nil {
		return nil, err
	}
	if size > maxPolicies {
		return &VolumePolicies{Why: tooMany}, nil
	}
	return p, nil
}

// volumeDetails copies what is kept of v, and says how large it is.
func volumeDetails(v *etcdsnapshot.PersistentVolume) (*VolumeDetails, int) {
	s := &v.Spec
	d := &VolumeDetails{Name: v.Metadata.Name, StorageClassName: s.StorageClassName, AccessModes: s.AccessModes,
		VolumeMode: s.VolumeMode, MountOptions: s.MountOptions, FSType: s.CSI.FSType, Attributes: s.CSI.VolumeAttributes,
		NodeStageSecret: s.CSI.NodeStageSecretRef, NodeExpandSecret: s.CSI.NodeExpandSecretRef}
	d.ClaimNamespace, d.ClaimName = s.ClaimRef.Namespace, s.ClaimRef.Name
	b, err := json.Marshal(d)
	if err != nil || len(b) > maxPolicyDetails {
		return nil, 0
	}
	// Through JSON, so that nothing holds on to the page v is from.
	kept := &VolumeDetails{}
	if err := json.Unmarshal(b, kept); err != nil {
		return nil, 0
	}
	return kept, len(b)
}

// store writes the policies once.
func (r *VolumePolicyReconciler) store(ctx context.Context, c *unstructured.Unstructured, p *VolumePolicies) error {
	p.ClusterUID, p.Asked = c.GetUID(), *c.GetDeletionTimestamp()
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(b) > maxPolicies { // JSON writes some characters longer
		*p = VolumePolicies{Why: tooMany, ClusterUID: p.ClusterUID, Asked: p.Asked}
		if b, err = json.Marshal(p); err != nil {
			return err
		}
	}
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: volumePoliciesName(c.GetName()),
		Labels: map[string]string{LabelClusterName: c.GetName()}}, Data: map[string][]byte{keyPolicies: b}}
	err = r.Create(ctx, s)
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	var old corev1.Secret
	if err := r.Get(ctx, client.ObjectKeyFromObject(s), &old); err != nil {
		return err
	}
	if p, err := readVolumePolicies(ctx, r, c); p != nil || err != nil {
		return err
	}
	// Of an earlier cluster with this name, or of an earlier deletion.
	if err := r.Delete(ctx, &old, client.Preconditions{UID: &old.UID}); client.IgnoreNotFound(err) != nil {
		return err
	}
	return errors.New("removed the volume policies of an earlier cluster of this name")
}

// SetupWithManager watches the Clusters.
func (r *VolumePolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		WithEventFilter(predicate.NewPredicateFuncs(func(o client.Object) bool { return !o.GetDeletionTimestamp().IsZero() })).
		WithOptions(controller.Options{MaxConcurrentReconciles: questions}).
		Named("volume-policies").
		Complete(r)
}
