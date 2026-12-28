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
	"net/netip"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// Managed monitoring (decision 0031): Grafana Mimir behind the monitoring
// gateway, in the namespace kurnik-monitoring. The operator writes each
// tenant's metrics quota into Mimir's runtime configuration, which Mimir
// rereads on its own.
const (
	// MonitoringNamespace holds Mimir, its object store and the gateway.
	// Without it, managed monitoring is not installed and the operator
	// writes nothing for it.
	MonitoringNamespace = "kurnik-monitoring"
	// MimirRuntimeConfigMap is Mimir's runtime configuration, which holds
	// the per-tenant limits; KeyMimirRuntime is its file.
	MimirRuntimeConfigMap = "kurnik-mimir-limits"
	KeyMimirRuntime       = "runtime.yaml"
	// mimirBurstFactor: Mimir's own default burst is twenty times its
	// default rate.
	mimirBurstFactor = 20
	// minBurst lets one full remote-write request through even at a low
	// rate: Mimir refuses a request with more samples than the burst, and
	// Prometheus sends up to 2000 per request.
	minBurst = 10000
)

// MonitoringTenantID is the tenant's id in the metrics backend, the
// X-Scope-OrgID the gateway sets (contract monitoring.md). The UID
// keeps a tenant that is deleted and made again under the same name apart
// from the old one's metrics; the name keeps it readable.
func MonitoringTenantID(t *kurnikv1.Tenant) string {
	return monitoring.TenantID(t)
}

// MonitoringEnabled says whether the tenant gets managed monitoring: its
// series quota is above zero.
func MonitoringEnabled(t *kurnikv1.Tenant) bool {
	return monitoring.Enabled(t)
}

// mimirLimits are the per-tenant limits kurnik sets, in Mimir's names. One that
// is left out has Mimir's global value.
type mimirLimits struct {
	MaxGlobalSeriesPerUser         int64   `json:"max_global_series_per_user,omitempty"`
	IngestionRate                  float64 `json:"ingestion_rate,omitempty"`
	IngestionBurstSize             int64   `json:"ingestion_burst_size,omitempty"`
	CompactorBlocksRetentionPeriod string  `json:"compactor_blocks_retention_period,omitempty"`
	// The networks that no webhook of an AlertReceiver reaches. Mimir's own list
	// of private networks takes no exceptions, so it is off where the
	// administrator allows one; the networks then have all the others.
	ReceiversBlockPrivateAddresses bool   `json:"alertmanager_receivers_firewall_block_private_addresses"`
	ReceiversBlockCIDRNetworks     string `json:"alertmanager_receivers_firewall_block_cidr_networks"`
}

// mimirRuntime is the runtime configuration file.
type mimirRuntime struct {
	Overrides map[string]mimirLimits `json:"overrides"`
}

// limitsOf turns a tenant's metrics quota into Mimir's limits. The API
// defaults every field; should rate or retention still be missing, they get
// the API's defaults here (a missing activeSeries means no monitoring, see
// MonitoringEnabled).
func limitsOf(q kurnikv1.MetricsQuota) mimirLimits {
	series := derefInt64(q.ActiveSeries)
	rate := derefInt64(q.SamplesPerSecond)
	if rate <= 0 {
		rate = 20000
	}
	days := int64(30)
	if q.RetentionDays != nil && *q.RetentionDays > 0 {
		days = int64(*q.RetentionDays)
	}
	return mimirLimits{
		MaxGlobalSeriesPerUser:         series,
		IngestionRate:                  float64(rate),
		IngestionBurstSize:             max(rate*mimirBurstFactor, minBurst),
		CompactorBlocksRetentionPeriod: fmt.Sprintf("%dh", days*24),
	}
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// RuntimeConfig renders Mimir's runtime configuration for these tenants:
// one entry per tenant; keys are sorted, so the
// same tenants give the same bytes. Webhooks for alerts reach allow, and never
// own. A tenant without managed monitoring, such as one being deleted, gets
// only these networks: Mimir may still have its Alertmanager configuration.
func RuntimeConfig(tenants []kurnikv1.Tenant, allow, own []netip.Prefix) ([]byte, error) {
	nets := webhookNetworks(allow, own)
	rt := mimirRuntime{Overrides: map[string]mimirLimits{}}
	for i := range tenants {
		t := &tenants[i]
		if t.UID == "" {
			continue
		}
		var l mimirLimits
		if MonitoringEnabled(t) {
			l = limitsOf(t.Spec.Quota.Metrics)
		}
		l.ReceiversBlockPrivateAddresses = len(allow) == 0
		l.ReceiversBlockCIDRNetworks = nets
		rt.Overrides[MonitoringTenantID(t)] = l
	}
	return yaml.Marshal(rt)
}

// webhookNetworks are the networks webhooks may not reach, as Mimir takes them.
func webhookNetworks(allow, own []netip.Prefix) string {
	blocks := monitoring.WebhookBlocks(allow, own)
	nets := make([]string, len(blocks))
	for i := range blocks {
		nets[i] = blocks[i].String()
	}
	return strings.Join(nets, ",")
}

// limitsResync picks up a new network of Services, which are not watched:
// Kubernetes before 1.33 does not have them as objects.
const limitsResync = 10 * time.Minute

// MonitoringLimitsReconciler writes every tenant's metrics quota into
// Mimir's runtime configuration.
type MonitoringLimitsReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=kurnik.run,resources=tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch

// Reconcile renders the runtime configuration from all tenants; the
// request only says that one of them changed.
func (r *MonitoringLimitsReconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: MonitoringNamespace}, &ns); err != nil {
		// Managed monitoring is not installed.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !ns.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	var tenants kurnikv1.TenantList
	if err := r.List(ctx, &tenants); err != nil {
		return ctrl.Result{}, err
	}
	settings, err := AlertingSettings(ctx, r.Client)
	if errors.Is(err, ErrAlertingSettings) {
		// What could be read is used; networks that do not parse are not
		// allowed. AlertReceiverReconciler tells the tenants.
		ctrl.LoggerFrom(ctx).Error(err, "the settings for alerts")
	} else if err != nil {
		return ctrl.Result{}, err
	}
	own, _, err := platformNetworks(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	conf, err := RuntimeConfig(tenants.Items, settings.WebhookAllow, own)
	if err != nil {
		return ctrl.Result{}, err
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: MimirRuntimeConfigMap}}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		if cm.Labels == nil {
			cm.Labels = map[string]string{}
		}
		cm.Labels["app.kubernetes.io/managed-by"] = "kurnik-operator"
		cm.Data = map[string]string{KeyMimirRuntime: string(conf)}
		return nil
	})
	if apierrors.IsNotFound(err) {
		return ctrl.Result{}, nil // the namespace went away meanwhile
	}
	return ctrl.Result{RequeueAfter: limitsResync}, err
}

// monitoringKey is the one request this reconciler works on.
var monitoringKey = ctrl.Request{NamespacedName: client.ObjectKey{Namespace: MonitoringNamespace, Name: MimirRuntimeConfigMap}}

// SetupWithManager sets up the controller with the Manager.
func (r *MonitoringLimitsReconciler) SetupWithManager(mgr ctrl.Manager) error {
	all := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []ctrl.Request {
		return []ctrl.Request{monitoringKey}
	})
	isRuntime := predicate.NewPredicateFuncs(func(o client.Object) bool {
		return o.GetNamespace() == MonitoringNamespace &&
			(o.GetName() == MimirRuntimeConfigMap || o.GetName() == GatewayEndpointConfigMap)
	})
	isMonitoringNS := predicate.NewPredicateFuncs(func(o client.Object) bool { return o.GetName() == MonitoringNamespace })
	return ctrl.NewControllerManagedBy(mgr).
		Named("monitoring-limits").
		// A Tenant's quota, its deletion, and the namespace appearing
		// when monitoring is installed after the tenants.
		Watches(&kurnikv1.Tenant{}, all, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{}, deletionChanged))).
		Watches(&corev1.Namespace{}, all, builder.WithPredicates(isMonitoringNS)).
		// What webhooks for alerts may not reach.
		Watches(&corev1.Secret{}, all, builder.WithPredicates(isAlertingSecret)).
		Watches(&kurnikv1.ProxmoxEnvironment{}, all, builder.WithPredicates(hostAddressesChanged)).
		Watches(&corev1.Node{}, all, builder.WithPredicates(nodeNetworksChanged)).
		// Someone else's edit of the file is written over at once; the gateway's
		// address is one that webhooks may not reach.
		Watches(&corev1.ConfigMap{}, all, builder.WithPredicates(isRuntime)).
		Complete(r)
}

// deletionChanged passes an object whose deletion started: a tenant being
// deleted keeps its generation.
var deletionChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectOld.GetDeletionTimestamp().IsZero() != e.ObjectNew.GetDeletionTimestamp().IsZero()
	},
}
