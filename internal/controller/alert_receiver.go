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
	"math/rand/v2"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

const (
	// AlertingSecret, in the system namespace, has the installation's settings
	// for alerts: the mail server and the networks webhooks may reach. kurnik
	// init writes it (contract monitoring.md, section 7b).
	AlertingSecret = "kurnik-alerting"
	// MaxAlertReceivers is how many AlertReceivers a tenant may have.
	MaxAlertReceivers = 10
)

// Reasons of an AlertReceiver that gets no alerts. The webhook refuses with the
// first three.
const (
	ReasonTooManyAlertReceivers    = "TooManyAlertReceivers"
	ReasonMailServerMissing        = "MailServerMissing"
	ReasonWebhookAddressNotAllowed = "WebhookAddressNotAllowed"
	ReasonMonitoringOff            = "MonitoringOff"
	ReasonAddressCheckNotReady     = "AddressCheckNotReady"
	ReasonSettingsInvalid          = "AlertingSettingsInvalid"
	ReasonNotWritten               = "NotWritten"
	ReasonTestAlertInvalid         = "TestAlertInvalid"

	conditionReady = "Ready"
	reasonReady    = "Ready"
)

// ErrAlertingSettings is a Secret with settings for alerts that do not parse.
var ErrAlertingSettings = errors.New("the settings for alerts have a mistake")

// AlertingSettings reads the installation's settings for alerts. With
// ErrAlertingSettings it returns what could be read.
func AlertingSettings(ctx context.Context, c client.Reader) (monitoring.AlertSettings, error) {
	var s corev1.Secret
	err := c.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: AlertingSecret}, &s)
	if client.IgnoreNotFound(err) != nil {
		return monitoring.AlertSettings{}, fmt.Errorf("reading Secret %s/%s: %w", SystemNamespace, AlertingSecret, err)
	}
	out, err := monitoring.ParseAlertSettings(s.Data)
	if err != nil {
		return out, fmt.Errorf("%w: Secret %s/%s: %w", ErrAlertingSettings, SystemNamespace, AlertingSecret, err)
	}
	return out, nil
}

// AlertReceiverRefusal says why alerts cannot be sent where spec says, with a
// stable reason, or "" when they can.
func AlertReceiverRefusal(spec *kurnikv1.AlertReceiverSpec, s monitoring.AlertSettings) (reason, message string) {
	switch {
	case spec.Email != nil && s.Mail == nil:
		return ReasonMailServerMissing, "This installation has no mail server, so alerts cannot be sent by e-mail. Ask the " +
			"platform's administrator to set one (kurnik init --alert-smtp-host), or use a webhook."
	case spec.Webhook != nil:
		if err := monitoring.CheckWebhookURL(spec.Webhook.URL, s.WebhookAllow); err != nil {
			return ReasonWebhookAddressNotAllowed, fmt.Sprintf("Alerts cannot be sent to the webhook's address: %v. Give an "+
				"https address on the internet. For a server in a private network, ask the platform's administrator to allow "+
				"its network (kurnik init --alert-webhook-allow).", err)
		}
	}
	return "", ""
}

// platformNetworks are the networks that no webhook of a tenant may reach, not
// even inside a network that the administrator allows: the Proxmox hosts, the
// management cluster with its pods and Services, the monitoring gateway and
// every tenant. known is false while the Proxmox hosts' addresses of an
// environment were never read.
func platformNetworks(ctx context.Context, c client.Reader) (own []netip.Prefix, known bool, err error) {
	add := func(s string) {
		if p, err := netip.ParsePrefix(s); err == nil {
			own = append(own, p.Masked())
		} else if a, err := netip.ParseAddr(s); err == nil {
			own = append(own, netip.PrefixFrom(a.WithZone(""), a.BitLen()))
		}
	}
	var envs kurnikv1.ProxmoxEnvironmentList
	if err := c.List(ctx, &envs); err != nil {
		return nil, false, err
	}
	known = true
	for i := range envs.Items {
		known = known && len(envs.Items[i].Status.HostAddresses) > 0
		for _, a := range envs.Items[i].Status.HostAddresses {
			add(a)
		}
	}
	var tenants kurnikv1.TenantList
	if err := c.List(ctx, &tenants); err != nil {
		return nil, false, err
	}
	for i := range tenants.Items {
		for _, s := range subnetsOf(&tenants.Items[i]) {
			add(s)
		}
	}
	var nodes corev1.NodeList
	if err := c.List(ctx, &nodes); err != nil {
		return nil, false, err
	}
	for i := range nodes.Items {
		for _, a := range nodeNetworks(&nodes.Items[i]) {
			add(a)
		}
	}
	var services networkingv1.ServiceCIDRList
	// Kubernetes before 1.33 does not have them.
	if err := c.List(ctx, &services); err != nil && !meta.IsNoMatchError(err) && !apierrors.IsNotFound(err) {
		return nil, false, err
	}
	for i := range services.Items {
		for _, n := range services.Items[i].Spec.CIDRs {
			add(n)
		}
	}
	var gw corev1.ConfigMap
	if err := c.Get(ctx, client.ObjectKey{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap}, &gw); client.IgnoreNotFound(err) != nil {
		return nil, false, err
	}
	if u, err := url.Parse(gw.Data["url"]); err == nil {
		add(u.Hostname())
	}
	return own, known, nil
}

// nodeNetworks are a management node's addresses and its pods' networks.
func nodeNetworks(n *corev1.Node) []string {
	out := slices.Clone(n.Spec.PodCIDRs)
	for _, a := range n.Status.Addresses {
		out = append(out, a.Address) // a name parses as neither
	}
	return out
}

// nodeNetworksChanged passes a node that came, went or changed its networks,
// not each of its status reports.
var nodeNetworksChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		o, ok1 := e.ObjectOld.(*corev1.Node)
		n, ok2 := e.ObjectNew.(*corev1.Node)
		return ok1 && ok2 && !slices.Equal(nodeNetworks(o), nodeNetworks(n))
	},
}

// hostAddressesChanged passes an environment whose hosts' addresses changed.
var hostAddressesChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		o, ok1 := e.ObjectOld.(*kurnikv1.ProxmoxEnvironment)
		n, ok2 := e.ObjectNew.(*kurnikv1.ProxmoxEnvironment)
		return ok1 && ok2 && !slices.Equal(o.Status.HostAddresses, n.Status.HostAddresses)
	},
}

// isAlertingSecret passes the Secret with the settings for alerts.
var isAlertingSecret = predicate.NewPredicateFuncs(func(o client.Object) bool {
	return o.GetNamespace() == SystemNamespace && o.GetName() == AlertingSecret
})

// MimirAlertmanager keeps a tenant's Alertmanager configuration in Mimir.
type MimirAlertmanager interface {
	SetAlertmanagerConfig(ctx context.Context, tenant string, config []byte) error
	DeleteAlertmanagerConfig(ctx context.Context, tenant string) error
}

// AlertReceiverReconciler writes each tenant's Alertmanager configuration from
// its AlertReceivers (decision 0047). It works on one Tenant at a time, by its
// name.
type AlertReceiverReconciler struct {
	client.Client
	Mimir MimirAlertmanager
}

// +kubebuilder:rbac:groups=kurnik.run,resources=alertreceivers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kurnik.run,resources=alertreceivers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=servicecidrs,verbs=get;list;watch

// Reconcile writes one tenant's configuration and says on each receiver whether
// it is in it.
func (r *AlertReceiverReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var t kurnikv1.Tenant
	if err := r.Get(ctx, req.NamespacedName, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if t.UID == "" {
		return ctrl.Result{}, nil
	}
	var list kurnikv1.AlertReceiverList
	if err := r.List(ctx, &list, client.InNamespace(TenantNamespace(t.Name))); err != nil {
		return ctrl.Result{}, err
	}
	receivers := slices.DeleteFunc(list.Items, func(a kurnikv1.AlertReceiver) bool { return !a.DeletionTimestamp.IsZero() })
	// The oldest are kept when there are too many.
	slices.SortFunc(receivers, func(a, b kurnikv1.AlertReceiver) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	installed, err := monitoringInstalled(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Also when the Tenant is being deleted: at once, as its clusters may take
	// long to go.
	if !installed || !MonitoringEnabled(&t) {
		if installed {
			if err := r.Mimir.DeleteAlertmanagerConfig(ctx, MonitoringTenantID(&t)); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, r.refuseAll(ctx, receivers, false, ReasonMonitoringOff, "Managed monitoring is off, so there are no "+
			"alerts to send. Ask the platform's administrator to install it, or to give the tenant a quota of metrics.")
	}
	settings, err := AlertingSettings(ctx, r.Client)
	switch {
	case errors.Is(err, ErrAlertingSettings):
		// What Mimir has stays: sending to an old address beats silence. What is
		// wrong with the settings is not for tenants.
		ctrl.LoggerFrom(ctx).Error(err, "the settings for alerts")
		return ctrl.Result{RequeueAfter: 10 * time.Minute}, r.refuseAll(ctx, receivers, true, ReasonSettingsInvalid,
			SettingsInvalid)
	case err != nil:
		return ctrl.Result{}, err
	}
	blocked, err := r.networksBlocked(ctx, &t, settings)
	if err != nil {
		return ctrl.Result{}, err
	}

	held := false
	refused := map[string][2]string{}
	var use []kurnikv1.AlertReceiver
	for i := range receivers {
		a := &receivers[i]
		reason, message := AlertReceiverRefusal(&a.Spec, settings)
		switch {
		case reason != "":
		case a.Spec.Webhook != nil && !blocked && !inUse(a):
			// One in use stays: a new environment that does not answer must not
			// silence every tenant.
			held = true
			reason, message = ReasonAddressCheckNotReady, "kurnik has not finished blocking the addresses that no webhook may "+
				"reach, such as those of the Proxmox hosts. It tries again by itself; if this stays, the platform's "+
				"administrator finds the cause in the conditions of the ProxmoxEnvironment."
		case len(use) == MaxAlertReceivers:
			reason, message = ReasonTooManyAlertReceivers, TooManyAlertReceivers
		}
		if reason != "" {
			refused[a.Name] = [2]string{reason, message}
			continue
		}
		use = append(use, *a)
	}
	id := MonitoringTenantID(&t)
	if len(use) == 0 {
		err = r.Mimir.DeleteAlertmanagerConfig(ctx, id)
	} else {
		var conf []byte
		if conf, err = monitoring.AlertmanagerConfig(t.Name, use, settings.Mail); err == nil {
			err = r.Mimir.SetAlertmanagerConfig(ctx, id, conf)
		}
	}
	for i := range receivers {
		a := &receivers[i]
		ok, reason, message, used := true, reasonReady, "", a.Generation
		if why, no := refused[a.Name]; no {
			ok, reason, message = false, why[0], why[1]
			used = 0
		} else if err != nil {
			// The error is Mimir's, for the administrator: it can name parts of
			// the configuration.
			ok, reason, message = false, ReasonNotWritten, "Managed monitoring did not take the receiver. kurnik tries again "+
				"every minute; if this stays, tell the platform's administrator."
		}
		if err != nil {
			used = a.Status.UsedGeneration // Mimir has what it had
		}
		if err := r.setReady(ctx, a, used, ok, reason, message); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "writing the Alertmanager configuration", "tenant", t.Name)
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	if held {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	// Again every hour, for a Mimir whose store was replaced.
	return ctrl.Result{RequeueAfter: platformRulesResync + time.Duration(rand.Int64N(int64(10*time.Minute)))}, nil
}

// networksBlocked says whether the tenant's limits have every network that no
// webhook may reach, so that none is used before.
func (r *AlertReceiverReconciler) networksBlocked(ctx context.Context, t *kurnikv1.Tenant, s monitoring.AlertSettings) (bool, error) {
	own, known, err := platformNetworks(ctx, r.Client)
	if err != nil || !known {
		return false, err
	}
	var cm corev1.ConfigMap
	if err := r.Get(ctx, monitoringKey.NamespacedName, &cm); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	var rt mimirRuntime
	if err := yaml.Unmarshal([]byte(cm.Data[KeyMimirRuntime]), &rt); err != nil {
		return false, nil //nolint:nilerr // MonitoringLimitsReconciler writes it again
	}
	l, ok := rt.Overrides[MonitoringTenantID(t)]
	return ok && l.ReceiversBlockCIDRNetworks == webhookNetworks(s.WebhookAllow, own), nil
}

// inUse says whether the receiver, as it is now, gets alerts already.
func inUse(a *kurnikv1.AlertReceiver) bool {
	return a.Status.UsedGeneration > 0 && a.Status.UsedGeneration == a.Generation
}

// SettingsInvalid tells a tenant about settings that do not parse, without
// their values.
const SettingsInvalid = "The installation's settings for alerts have a mistake, so changes to receivers do not take effect. " +
	"Ask the platform's administrator to set them again with kurnik init; the operator's log says what is wrong."

// TooManyAlertReceivers says what to do about too many receivers.
var TooManyAlertReceivers = fmt.Sprintf("The tenant has %d alert receivers already, which is the most it can have. Delete one, "+
	"or add the address to an e-mail receiver there is.", MaxAlertReceivers)

// tenantNameOf is TenantNamespace the other way round.
func tenantNameOf(ns string) (string, bool) { return strings.CutPrefix(ns, TenantNamespace("")) }

// refuseAll says the same on every receiver. keep is for when Mimir still sends
// to those in use.
func (r *AlertReceiverReconciler) refuseAll(ctx context.Context, receivers []kurnikv1.AlertReceiver, keep bool, reason, message string) error {
	for i := range receivers {
		used := receivers[i].Status.UsedGeneration
		if !keep {
			used = 0
		}
		if err := r.setReady(ctx, &receivers[i], used, false, reason, message); err != nil {
			return err
		}
	}
	return nil
}

func (r *AlertReceiverReconciler) setReady(ctx context.Context, a *kurnikv1.AlertReceiver, used int64, ok bool, reason, message string) error {
	was := a.DeepCopy()
	a.Status.UsedGeneration = used
	setCond(&a.Status.Conditions, a.Generation, conditionReady, ok, reason, message)
	if reflect.DeepEqual(was.Status, a.Status) {
		return nil
	}
	// AlertTestReconciler writes a condition too.
	return client.IgnoreNotFound(r.Status().Patch(ctx, a, client.MergeFromWithOptions(was, client.MergeFromWithOptimisticLock{})))
}

// SetupWithManager sets up the controller with the Manager.
func (r *AlertReceiverReconciler) SetupWithManager(mgr ctrl.Manager) error {
	all := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []ctrl.Request {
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
	tenantOf := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		// Reconcile lists the namespace of that Tenant, if there is one.
		name, ok := tenantNameOf(o.GetNamespace())
		if !ok {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: name}}}
	})
	isMonitoringNS := predicate.NewPredicateFuncs(func(o client.Object) bool { return o.GetName() == MonitoringNamespace })
	return ctrl.NewControllerManagedBy(mgr).
		Named("alert-receiver").
		For(&kurnikv1.Tenant{}, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{}, deletionChanged))).
		Watches(&kurnikv1.AlertReceiver{}, tenantOf, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{}, deletionChanged))).
		Watches(&corev1.Secret{}, all, builder.WithPredicates(isAlertingSecret)).
		Watches(&corev1.Namespace{}, all, builder.WithPredicates(isMonitoringNS)).
		Watches(&kurnikv1.ProxmoxEnvironment{}, all, builder.WithPredicates(hostAddressesChanged)).
		Complete(r)
}
