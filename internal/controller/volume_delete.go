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
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

// VolumeAPI is what deleting a volume needs from Proxmox.
type VolumeAPI interface {
	Get(ctx context.Context, path string, query url.Values, out any) error
	Delete(ctx context.Context, path string, params url.Values, out any) error
	WaitTask(ctx context.Context, upid string) error
}

// VolumeDeletionReconciler deletes the volumes that volume guards ask for
// (decision 0027): a CSI token may not delete, because on a shared storage
// that right reaches every tenant's disks. The operator deletes with the
// platform token, and only a volume that is the tenant's and that no VM uses.
// What decides this comes from the Tenant and the ProxmoxEnvironment; the
// request gives only the volume ID.
type VolumeDeletionReconciler struct {
	client.Client
	Recorder record.EventRecorder
	// Proxmox returns the platform client; nil means platformClient.
	Proxmox func(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (VolumeAPI, error)
}

// recheckRefused is how often a refused request is checked again: what
// refused it (a node, a storage, the tenant's VMIDs) may since have changed.
const recheckRefused = 10 * time.Minute

// errRefused is a request the operator will not carry out as it stands.
type errRefused struct{ why string }

func (e errRefused) Error() string { return e.why }

// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;update;patch;delete

// Reconcile carries out one request.
func (r *VolumeDeletionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cm corev1.ConfigMap
	if err := r.Get(ctx, req.NamespacedName, &cm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if cm.Labels[volumeguard.LabelVolumeDelete] == "" {
		return ctrl.Result{}, nil
	}
	id := cm.Data[volumeguard.KeyVolumeID]
	err := r.deleteVolume(ctx, cm.Namespace, id)
	var refused errRefused
	switch {
	case errors.As(err, &refused):
		why := refused.why + "; kurnik checks again every 10 minutes. An admin who removes the cause, " +
			"or decides the volume stays, may delete this ConfigMap"
		if cm.Annotations[volumeguard.AnnotationRefused] == why {
			return ctrl.Result{RequeueAfter: recheckRefused}, nil
		}
		r.Recorder.Eventf(&cm, corev1.EventTypeWarning, "VolumeNotDeleted", "volume %s: %s", id, refused.why)
		if cm.Annotations == nil {
			cm.Annotations = map[string]string{}
		}
		cm.Annotations[volumeguard.AnnotationRefused] = why
		return ctrl.Result{RequeueAfter: recheckRefused}, r.Update(ctx, &cm)
	case err != nil:
		// No longer refused, but not done yet: drop a stale reason.
		if cm.Annotations[volumeguard.AnnotationRefused] != "" {
			delete(cm.Annotations, volumeguard.AnnotationRefused)
			if uerr := r.Update(ctx, &cm); uerr != nil {
				return ctrl.Result{}, uerr
			}
		}
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("deleted a released volume", "namespace", cm.Namespace,
		"cluster", cm.Labels[volumeguard.LabelVolumeDelete], "volume", id)
	return ctrl.Result{}, client.IgnoreNotFound(r.Delete(ctx, &cm))
}

// deleteVolume deletes volume id, region/zone/storage/disk, of the tenant
// whose namespace ns is. A volume that is gone already is no error.
func (r *VolumeDeletionReconciler) deleteVolume(ctx context.Context, ns, id string) error {
	t, env, err := tenantOfNamespace(ctx, r.Client, ns)
	if err != nil {
		return err
	}
	cr := t.Status.Proxmox.ControllerVMIDs
	owner := volumeguard.DiskOwner(id)
	if cr == nil || owner < cr.Start || owner > cr.End {
		return errRefused{fmt.Sprintf("the volume is not named after one of tenant %s's controller VMIDs", t.Name)}
	}
	p := volumeguard.Policy{VMID: owner, Storages: tenantStorages(t, env)}
	if err := p.Owns(id); err != nil {
		return errRefused{err.Error()}
	}
	parts := strings.SplitN(id, "/", 4)
	// The zone is the node of a node-local storage, and empty for a shared
	// one, which every node reaches.
	node, storage, volid := parts[1], parts[2], parts[2]+":"+parts[3]
	switch {
	case len(env.Status.Nodes) == 0:
		return fmt.Errorf("environment %s lists no Proxmox node", env.Name)
	case node == "":
		node = env.Status.Nodes[0]
	case !slices.Contains(env.Status.Nodes, node):
		return errRefused{fmt.Sprintf("node %q is not one of environment %s's nodes", node, env.Name)}
	}
	newClient := r.Proxmox
	if newClient == nil {
		newClient = r.platformClient
	}
	px, err := newClient(ctx, env)
	if err != nil {
		return err
	}
	vm, err := usedBy(ctx, px, t, volid)
	if err != nil {
		return err
	}
	if vm != 0 {
		// The CSI provisioner deletes only detached volumes; a VM that
		// still holds this one is a request to retry, not to refuse.
		return fmt.Errorf("volume %s is still attached to VM %d", volid, vm)
	}
	path := "/nodes/" + url.PathEscape(node) + "/storage/" + url.PathEscape(storage) + "/content/" + url.PathEscape(volid)
	var upid string
	if err := px.Delete(ctx, path, nil, &upid); err != nil {
		if proxmox.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("deleting volume %s: %w", volid, err)
	}
	// Proxmox deletes in a task; a task that fails leaves the volume.
	if upid != "" {
		if err := px.WaitTask(ctx, upid); err != nil {
			return fmt.Errorf("deleting volume %s: %w", volid, err)
		}
	}
	return nil
}

func (r *VolumeDeletionReconciler) platformClient(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (VolumeAPI, error) {
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return nil, err
	}
	return platformClient(ctx, r.Client, inst, env, nil)
}

// usedBy returns a VM of the tenant whose configuration holds volid, or 0.
// The CSI plugin attaches volumes only to the tenant's VMs.
func usedBy(ctx context.Context, px VolumeAPI, t *kurnikv1.Tenant, volid string) (int, error) {
	rng := t.Status.Proxmox.VMIDRange
	if rng == nil {
		return 0, fmt.Errorf("tenant %s has no VMID range yet", t.Name)
	}
	var vms []struct {
		VMID int    `json:"vmid"`
		Node string `json:"node"`
		Type string `json:"type"`
	}
	if err := px.Get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &vms); err != nil {
		return 0, err
	}
	for _, v := range vms {
		if v.Type != "qemu" || v.VMID < rng.Start || v.VMID > rng.End {
			continue
		}
		// The configuration with pending changes, and as it runs now: a
		// disk being unplugged is in the second until it is gone.
		path := "/nodes/" + url.PathEscape(v.Node) + "/qemu/" + strconv.Itoa(v.VMID) + "/config"
		for _, q := range []url.Values{nil, {"current": {"1"}}} {
			var conf map[string]any
			if err := px.Get(ctx, path, q, &conf); err != nil {
				return 0, err
			}
			for _, val := range conf {
				s, ok := val.(string)
				if ok && (s == volid || strings.HasPrefix(s, volid+",")) {
					return v.VMID, nil
				}
			}
		}
	}
	return 0, nil
}

// tenantOfNamespace reads the Tenant whose namespace ns is, and its
// environment.
func tenantOfNamespace(ctx context.Context, c client.Client, ns string) (*kurnikv1.Tenant, *kurnikv1.ProxmoxEnvironment, error) {
	var n corev1.Namespace
	if err := c.Get(ctx, client.ObjectKey{Name: ns}, &n); err != nil {
		return nil, nil, err
	}
	tenant := n.Labels[LabelTenant]
	if tenant == "" || TenantNamespace(tenant) != ns {
		return nil, nil, errRefused{fmt.Sprintf("namespace %s belongs to no tenant", ns)}
	}
	var t kurnikv1.Tenant
	if err := c.Get(ctx, client.ObjectKey{Name: tenant}, &t); err != nil {
		return nil, nil, fmt.Errorf("reading tenant %s: %w", tenant, err)
	}
	var env kurnikv1.ProxmoxEnvironment
	if err := c.Get(ctx, client.ObjectKey{Name: t.Spec.EnvironmentName}, &env); err != nil {
		return nil, nil, err
	}
	return &t, &env, nil
}

// SetupWithManager watches the requests, ConfigMaps labelled
// kurnik.run/volume-delete.
func (r *VolumeDeletionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	isRequest := predicate.NewPredicateFuncs(func(o client.Object) bool {
		return o.GetLabels()[volumeguard.LabelVolumeDelete] != ""
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.ConfigMap{}, builder.WithPredicates(isRequest)).
		Named("volume-deletion").
		Complete(r)
}
