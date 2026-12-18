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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// FinalizerMonitoring holds a Tenant until Mimir has deleted its metrics,
// rules and Alertmanager configuration (contract monitoring.md, section 6).
const FinalizerMonitoring = "kurnik.run/monitoring-data"

// MimirTenants keeps the platform's part of a tenant in Mimir.
type MimirTenants interface {
	// SetPlatformRules writes the platform's default alerts.
	SetPlatformRules(ctx context.Context, tenant string) error
	// DeleteTenant deletes everything Mimir keeps for a tenant.
	DeleteTenant(ctx context.Context, tenant string) error
}

// platformRulesResync is how often the platform's rules are written
// again, for a Mimir whose rule store was replaced (another object store).
const platformRulesResync = time.Hour

// MonitoringDataReconciler keeps the platform's part of each Tenant in
// managed monitoring: its default alerts (contract monitoring.md, section
// 7) and, when the Tenant is removed, the deletion of its data (section
// 6). While monitoring is installed every Tenant carries
// FinalizerMonitoring.
type MonitoringDataReconciler struct {
	client.Client
	Recorder record.EventRecorder
	Mimir    MimirTenants
}

// +kubebuilder:rbac:groups=kurnik.run,resources=tenants,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=kurnik.run,resources=tenants/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;delete

// Reconcile adds the finalizer, or on deletion asks Mimir to delete the
// tenant's data and then removes it.
func (r *MonitoringDataReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var t kurnikv1.Tenant
	if err := r.Get(ctx, req.NamespacedName, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	installed, err := r.monitoringInstalled(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if t.DeletionTimestamp.IsZero() {
		if !installed {
			return ctrl.Result{}, nil
		}
		if controllerutil.AddFinalizer(&t, FinalizerMonitoring) {
			// The update brings the Tenant back here.
			return ctrl.Result{}, r.Update(ctx, &t)
		}
		if !MonitoringEnabled(&t) {
			return ctrl.Result{}, nil
		}
		if err := r.Mimir.SetPlatformRules(ctx, MonitoringTenantID(&t)); err != nil {
			r.Recorder.Eventf(&t, corev1.EventTypeWarning, "PlatformRulesNotSet",
				"Mimir did not take the platform's default alerts: %v. Retrying; check that Mimir in namespace %s runs.",
				err, MonitoringNamespace)
			return ctrl.Result{RequeueAfter: time.Minute}, nil
		}
		return ctrl.Result{RequeueAfter: platformRulesResync}, nil
	}
	if !controllerutil.ContainsFinalizer(&t, FinalizerMonitoring) {
		return ctrl.Result{}, nil
	}
	// Without monitoring there is nothing left to delete: removing it
	// deletes its store with it.
	if installed && t.UID != "" {
		// Nothing may write once Mimir deletes: the tenant's clusters
		// (whose agents write) are gone only when the Proxmox finalizer
		// is, and every credential of the tenant goes first.
		if controllerutil.ContainsFinalizer(&t, FinalizerProxmox) {
			return ctrl.Result{}, nil
		}
		if wait, err := r.revokeAll(ctx, MonitoringTenantID(&t)); err != nil || wait {
			return ctrl.Result{RequeueAfter: credentialGrace}, err
		}
		if err := r.Mimir.DeleteTenant(ctx, MonitoringTenantID(&t)); err != nil {
			r.Recorder.Eventf(&t, corev1.EventTypeWarning, "MonitoringDataNotDeleted",
				"Mimir did not delete the tenant's metrics, rules and alerting configuration: %v. The tenant "+
					"is kept until it does; check that Mimir in namespace %s runs.", err, MonitoringNamespace)
			return ctrl.Result{RequeueAfter: time.Minute}, nil
		}
		r.Recorder.Event(&t, corev1.EventTypeNormal, "MonitoringDataDeleted",
			"Mimir deleted the tenant's rules and alerting configuration; its stored metrics are marked for deletion")
	}
	controllerutil.RemoveFinalizer(&t, FinalizerMonitoring)
	err = r.Update(ctx, &t)
	if apierrors.IsNotFound(err) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, err
}

// credentialGrace is how long a revoked credential is given to leave
// every gateway replica (they watch the Secrets) before Mimir deletes.
const credentialGrace = 30 * time.Second

// revokeAll deletes every gateway credential of the tenant, whatever its
// role, and says whether any was there.
func (r *MonitoringDataReconciler) revokeAll(ctx context.Context, tenantID string) (bool, error) {
	var creds corev1.SecretList
	if err := r.List(ctx, &creds, client.InNamespace(CredentialsNamespace),
		client.HasLabels{monitoring.LabelCredential}); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	found := false
	for i := range creds.Items {
		if string(creds.Items[i].Data[monitoring.KeyTenantID]) != tenantID {
			continue
		}
		found = true
		if err := r.Delete(ctx, &creds.Items[i]); client.IgnoreNotFound(err) != nil {
			return true, err
		}
	}
	return found, nil
}

// monitoringInstalled says whether managed monitoring is installed and
// not being removed.
func (r *MonitoringDataReconciler) monitoringInstalled(ctx context.Context) (bool, error) {
	var ns corev1.Namespace
	err := r.Get(ctx, client.ObjectKey{Name: MonitoringNamespace}, &ns)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil && ns.DeletionTimestamp.IsZero(), err
}

// SetupWithManager sets up the controller with the Manager.
func (r *MonitoringDataReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Installing monitoring after the tenants gives each the finalizer.
	allTenants := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []ctrl.Request {
		var tenants kurnikv1.TenantList
		if err := mgr.GetClient().List(ctx, &tenants); err != nil {
			return nil
		}
		reqs := make([]ctrl.Request, 0, len(tenants.Items))
		for _, t := range tenants.Items {
			reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKey{Name: t.Name}})
		}
		return reqs
	})
	isMonitoringNS := predicate.NewPredicateFuncs(func(o client.Object) bool { return o.GetName() == MonitoringNamespace })
	return ctrl.NewControllerManagedBy(mgr).
		Named("monitoring-data").
		For(&kurnikv1.Tenant{}).
		Watches(&corev1.Namespace{}, allTenants, builder.WithPredicates(isMonitoringNS)).
		Complete(r)
}
