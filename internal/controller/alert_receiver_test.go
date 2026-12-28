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
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

type fakeAlertmanager struct {
	conf    string
	deleted int
	err     error
}

func (m *fakeAlertmanager) SetAlertmanagerConfig(_ context.Context, tenant string, conf []byte) error {
	if tenant != "team-a_u1" {
		return fmt.Errorf("tenant %q", tenant)
	}
	if m.err == nil {
		m.conf = string(conf)
	}
	return m.err
}

func (m *fakeAlertmanager) DeleteAlertmanagerConfig(context.Context, string) error {
	if m.err == nil {
		m.conf = ""
		m.deleted++
	}
	return m.err
}

func mailTo(name string, age time.Duration) *kurnikv1.AlertReceiver {
	return &kurnikv1.AlertReceiver{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-team-a", Name: name,
		Generation:        3,
		CreationTimestamp: metav1.NewTime(time.Unix(1_800_000_000, 0).Add(-age))},
		Spec: kurnikv1.AlertReceiverSpec{Email: &kurnikv1.EmailReceiver{To: []kurnikv1.EmailAddress{"ops@example.com"}}}}
}

func hookTo(url string) *kurnikv1.AlertReceiver {
	r := mailTo("hook", 0)
	r.Spec = kurnikv1.AlertReceiverSpec{Webhook: &kurnikv1.WebhookReceiver{URL: url, Format: kurnikv1.WebhookSlack}}
	return r
}

func alertingSecret(data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: AlertingSecret}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func environment(hosts ...string) *kurnikv1.ProxmoxEnvironment {
	e := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "main"}}
	e.Status.HostAddresses = hosts
	return e
}

var withMail = map[string]string{monitoring.KeySMTPHost: "mail.example.com:587", monitoring.KeySMTPFrom: "kurnik@example.com"}

// setInUse makes a receiver look as after a mistake in the settings: not Ready,
// but Mimir sends to it.
func setInUse(t *testing.T, cl client.Client, name string) {
	t.Helper()
	ctx := context.Background()
	var a kurnikv1.AlertReceiver
	if err := cl.Get(ctx, client.ObjectKey{Namespace: "tenant-team-a", Name: name}, &a); err != nil {
		t.Fatal(err)
	}
	setCond(&a.Status.Conditions, a.Generation, conditionReady, false, ReasonSettingsInvalid, "")
	a.Status.UsedGeneration = a.Generation
	if err := cl.Status().Update(ctx, &a); err != nil {
		t.Fatal(err)
	}
}

func TestAlertReceivers(t *testing.T) {
	const good = "https://hooks.example.com/secret"
	many := make([]client.Object, 0, MaxAlertReceivers+1)
	for i := range MaxAlertReceivers + 1 {
		many = append(many, mailTo(fmt.Sprintf("r%02d", i), time.Duration(i)*time.Hour))
	}
	for _, tc := range []struct {
		name string
		objs []client.Object
		// off is a tenant without a quota of metrics.
		off      bool
		mimirErr error
		// want is the reason of each receiver's Ready.
		want map[string]string
		// inUse says that the receivers get alerts already; noLimits that the
		// limits were not written yet; deleting that the Tenant is.
		inUse, noLimits, deleting bool
		// sent are the receivers in the configuration; kept says that Mimir was
		// not asked at all.
		sent []string
		kept bool
	}{
		{name: "both kinds", objs: []client.Object{mailTo("mail", 0), hookTo(good), alertingSecret(withMail), environment("192.0.2.1/32")},
			want: map[string]string{"mail": reasonReady, "hook": reasonReady}, sent: []string{"hook", "mail"}},
		{name: "no mail server", objs: []client.Object{mailTo("mail", 0), hookTo(good), environment("192.0.2.1/32")},
			want: map[string]string{"mail": ReasonMailServerMissing, "hook": reasonReady}, sent: []string{"hook"}},
		{name: "private address", objs: []client.Object{hookTo("https://10.0.0.1/"), environment("192.0.2.1/32")},
			want: map[string]string{"hook": ReasonWebhookAddressNotAllowed}},
		{name: "allowed private address", objs: []client.Object{hookTo("https://10.0.0.1/"), environment("192.0.2.1/32"),
			alertingSecret(map[string]string{monitoring.KeyWebhookAllow: "10.0.0.0/24"})},
			want: map[string]string{"hook": reasonReady}, sent: []string{"hook"}},
		{name: "Proxmox addresses never read", objs: []client.Object{mailTo("mail", 0), hookTo(good), alertingSecret(withMail), environment()},
			want: map[string]string{"mail": reasonReady, "hook": ReasonAddressCheckNotReady}, sent: []string{"mail"}},
		{name: "too many: the oldest stay", objs: append(many, alertingSecret(withMail)),
			want: map[string]string{"r00": ReasonTooManyAlertReceivers, "r01": reasonReady, "r10": reasonReady},
			sent: []string{"r01", "r10"}},
		{name: "monitoring off", off: true, objs: []client.Object{mailTo("mail", 0), alertingSecret(withMail)},
			want: map[string]string{"mail": ReasonMonitoringOff}},
		{name: "settings that do not parse", objs: []client.Object{mailTo("mail", 0),
			alertingSecret(map[string]string{monitoring.KeySMTPHost: "smtp://k:hunter2@mail.example.com:25"})},
			want: map[string]string{"mail": ReasonSettingsInvalid}, kept: true},
		{name: "Mimir down", objs: []client.Object{mailTo("mail", 0), alertingSecret(withMail)}, mimirErr: errors.New("password hunter2"),
			want: map[string]string{"mail": ReasonNotWritten}, kept: true},
		{name: "none"},
		{name: "a new environment does not silence a webhook in use", inUse: true, objs: []client.Object{hookTo(good), environment()},
			want: map[string]string{"hook": reasonReady}, sent: []string{"hook"}},
		{name: "a mistake in the settings leaves what is in use", inUse: true, kept: true,
			objs: []client.Object{hookTo(good), alertingSecret(map[string]string{monitoring.KeySMTPHost: "x"})},
			want: map[string]string{"hook": ReasonSettingsInvalid}},
		{name: "limits not written yet", noLimits: true, objs: []client.Object{hookTo(good), environment("192.0.2.1/32")},
			want: map[string]string{"hook": ReasonAddressCheckNotReady}},
		{name: "Tenant being deleted", deleting: true, objs: []client.Object{mailTo("mail", 0), alertingSecret(withMail)},
			want: map[string]string{"mail": ReasonMonitoringOff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			series := int64(1000)
			if tc.off {
				series = 0
			}
			tn := metricsTenant("team-a", "u1", &series, nil, nil)
			tn.Finalizers = []string{FinalizerProxmox}
			objs := append([]client.Object{tn,
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: MonitoringNamespace}}}, tc.objs...)
			cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).
				WithStatusSubresource(&kurnikv1.AlertReceiver{}).Build()
			if !tc.noLimits {
				if _, err := (&MonitoringLimitsReconciler{Client: cl}).Reconcile(ctx, monitoringKey); err != nil {
					t.Fatal(err)
				}
			}
			if tc.deleting {
				if err := cl.Delete(ctx, tn); err != nil {
					t.Fatal(err)
				}
			}
			if tc.inUse {
				for name := range tc.want {
					setInUse(t, cl, name)
				}
			}
			m := &fakeAlertmanager{err: tc.mimirErr}
			r := &AlertReceiverReconciler{Client: cl, Mimir: m}
			if _, err := r.Reconcile(ctx, teamA); err != nil {
				t.Fatal(err)
			}
			for name, reason := range tc.want {
				var a kurnikv1.AlertReceiver
				if err := cl.Get(ctx, client.ObjectKey{Namespace: "tenant-team-a", Name: name}, &a); err != nil {
					t.Fatal(err)
				}
				c := meta.FindStatusCondition(a.Status.Conditions, conditionReady)
				if c == nil || c.Reason != reason || (c.Status == metav1.ConditionTrue) != (reason == reasonReady) {
					t.Errorf("%s: condition %+v, want reason %s", name, c, reason)
				} else if strings.Contains(c.Message, "hunter2") || strings.Contains(c.Message, "secret") {
					t.Errorf("%s: the message has a secret: %s", name, c.Message)
				}
				used := tc.inUse && tc.kept || reason == reasonReady
				if (a.Status.UsedGeneration == 3) != used {
					t.Errorf("%s: usedGeneration %d", name, a.Status.UsedGeneration)
				}
			}
			if len(tc.sent) == 0 && (m.conf != "" || (m.deleted == 0) != tc.kept) {
				t.Errorf("deleted %d times, configuration %q", m.deleted, m.conf)
			}
			for _, name := range tc.sent {
				if !strings.Contains(m.conf, "receiver/"+name+"\n") {
					t.Errorf("%s is not in the configuration:\n%s", name, m.conf)
				}
			}
			for name, reason := range tc.want {
				if reason != reasonReady && strings.Contains(m.conf, "receiver/"+name+"\n") {
					t.Errorf("%s is in the configuration", name)
				}
			}
		})
	}
}

// What webhooks may not reach goes into every tenant's limits, whatever the
// administrator allows.
func TestLimitsBlockPlatformNetworks(t *testing.T) {
	ctx := context.Background()
	series := int64(1000)
	a := metricsTenant("team-a", "u1", &series, nil, nil)
	b := metricsTenant("team-b", "u2", &series, nil, nil)
	b.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "198.51.100.0/25"}}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "mgmt"}, Spec: corev1.NodeSpec{PodCIDRs: []string{"10.244.0.0/24"}},
		Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: "mgmt"},
			{Type: corev1.NodeInternalIP, Address: "10.5.0.2"}}}}
	svc := &networkingv1.ServiceCIDR{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes"},
		Spec: networkingv1.ServiceCIDRSpec{CIDRs: []string{"10.96.0.0/16"}}}
	gw := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap},
		Data: map[string]string{"url": "https://203.0.113.9:30443"}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(a, b, node, svc, gw, environment("192.0.2.1/32", "2001:db8::1/128"),
		// The mistake in the mail server does not touch the allowed network.
		alertingSecret(map[string]string{monitoring.KeyWebhookAllow: "10.0.0.0/8", monitoring.KeySMTPHost: "x"}),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: MonitoringNamespace}}).Build()
	res, err := (&MonitoringLimitsReconciler{Client: cl}).Reconcile(ctx, monitoringKey)
	if err != nil || res.RequeueAfter != limitsResync {
		t.Fatal(res, err)
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, monitoringKey.NamespacedName, &cm); err != nil {
		t.Fatal(err)
	}
	var rt mimirRuntime
	if err := yaml.Unmarshal([]byte(cm.Data[KeyMimirRuntime]), &rt); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"team-a_u1", "team-b_u2"} {
		l := rt.Overrides[id]
		if l.ReceiversBlockPrivateAddresses {
			t.Errorf("%s: Mimir's own list blocks what the administrator allows", id)
		}
		nets := "," + l.ReceiversBlockCIDRNetworks + ","
		for _, n := range []string{"192.0.2.1/32", "2001:db8::1/128", "198.51.100.0/25", "10.244.0.0/24", "10.5.0.2/32", "10.96.0.0/16",
			"203.0.113.9/32", "127.0.0.0/8", "192.168.0.0/16"} {
			if !strings.Contains(nets, ","+n+",") {
				t.Errorf("%s: %s is not blocked: %s", id, n, nets)
			}
		}
		if strings.Contains(nets, ",10.0.0.0/8,") {
			t.Errorf("%s: the allowed network is blocked", id)
		}
	}
}
