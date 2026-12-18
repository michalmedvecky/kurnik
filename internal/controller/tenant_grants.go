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
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// GrantsResync is how often a tenant's pool, VMs and bootstrap storage are
// checked for grants kurnik did not make.
const GrantsResync = time.Minute

// ReasonForeignGrantRemoved is the reason of the event kurnik records on a
// Tenant when it removed such a grant.
const ReasonForeignGrantRemoved = "ForeignGrantRemoved"

// ReasonForeignGrantNotRemoved is the reason of the event when kurnik could
// not remove one.
const ReasonForeignGrantNotRemoved = "ForeignGrantNotRemoved"

// GrantAPI is what removing foreign grants needs from Proxmox.
type GrantAPI interface {
	RemoveForeignGrants(ctx context.Context, p proxmox.TenantPlan) ([]proxmox.Grant, error)
}

// TenantGrantsReconciler removes, every minute, the grants on a tenant's
// pool, VMs and bootstrap storage that kurnik did not make. Proxmox lets the
// tenant's CAPMOX token set ACLs there for anyone, another tenant's token
// included, because managing a VM or storage stands in for
// Permissions.Modify on it; the product owner decided on 2026-12-18 that
// kurnik takes such grants back (contract "Proxmox privileges per
// component", section 7, point 10).
type TenantGrantsReconciler struct {
	client.Client
	Recorder record.EventRecorder
	// Proxmox returns the platform client; nil means platformClient.
	Proxmox func(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (GrantAPI, error)
}

// Reconcile checks one tenant.
func (r *TenantGrantsReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var t kurnikv1.Tenant
	if err := r.Get(ctx, req.NamespacedName, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// Also while a deletion waits for the tenant's clusters: its VMs still
	// run. Once the pool is gone there is nothing to check.
	if len(t.Spec.Network.Subnets) == 0 {
		return ctrl.Result{}, nil
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	var env kurnikv1.ProxmoxEnvironment
	if err := r.Get(ctx, client.ObjectKey{Name: t.Spec.EnvironmentName}, &env); err != nil {
		return ctrl.Result{RequeueAfter: GrantsResync}, client.IgnoreNotFound(err)
	}
	newClient := r.Proxmox
	if newClient == nil {
		newClient = func(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (GrantAPI, error) {
			return platformClient(ctx, r.Client, inst, env, nil)
		}
	}
	px, err := newClient(ctx, &env)
	if err != nil {
		return ctrl.Result{}, err
	}
	removed, err := px.RemoveForeignGrants(ctx, tenantPlan(inst, &env, &t))
	if len(removed) > 0 {
		names := make([]string, 0, len(removed))
		for _, g := range removed {
			names = append(names, g.String())
		}
		logf.FromContext(ctx).Info("removed grants kurnik did not make", "tenant", t.Name, "grants", names)
		r.Recorder.Eventf(&t, corev1.EventTypeWarning, ReasonForeignGrantRemoved,
			"kurnik removed grants on the tenant's Proxmox objects that it did not make: %s. Only kurnik grants "+
				"access to a tenant's VMs. The tenant's own CAPMOX token can make such a grant; if nobody on the "+
				"platform did it, treat that token as leaked: delete Secret %s in namespace %s and kurnik makes a "+
				"new one.", strings.Join(names, "; "), SecretName("capmox"), TenantNamespace(t.Name))
	}
	if err != nil {
		r.Recorder.Eventf(&t, corev1.EventTypeWarning, ReasonForeignGrantNotRemoved,
			"kurnik could not remove grants on the tenant's Proxmox objects that it did not make: %v. Remove them "+
				"by hand in Datacenter, Permissions. A VM in the tenant's pool outside the installation's VMIDs is "+
				"not kurnik's to change; delete it or move it out of the pool.", err)
		return ctrl.Result{}, fmt.Errorf("removing foreign grants of tenant %s: %w", t.Name, err)
	}
	return ctrl.Result{RequeueAfter: GrantsResync}, nil
}

// SetupWithManager watches Tenants.
func (r *TenantGrantsReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kurnikv1.Tenant{}).
		Named("tenant-grants").
		Complete(r)
}
