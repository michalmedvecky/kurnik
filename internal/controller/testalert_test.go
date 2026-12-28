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
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

type fakeTests struct {
	sent  []string
	count map[string]monitoring.Deliveries
}

func (m *fakeTests) SendTestAlert(_ context.Context, tenant, receiver, id string, _ time.Time) error {
	m.sent = append(m.sent, tenant+" "+receiver+" "+id)
	return nil
}

func (m *fakeTests) Deliveries(_ context.Context, tenant, integration string) (monitoring.Deliveries, error) {
	return m.count[tenant+"/"+integration], nil
}

type testFixture struct {
	*testing.T
	cl  client.Client
	m   *fakeTests
	r   *AlertTestReconciler
	now time.Time
}

// newTestFixture has receivers that are in use, each with a test asked for.
func newTestFixture(t *testing.T, receivers ...*kurnikv1.AlertReceiver) *testFixture {
	series := int64(1000)
	objs := make([]client.Object, 0, 1+len(receivers))
	objs = append(objs, metricsTenant("team-a", "u1", &series, nil, nil))
	for _, a := range receivers {
		a.UID = types.UID("uid-" + a.Name)
		a.Annotations = map[string]string{AnnotationTestAlert: "1"}
		if a.Status.Conditions == nil {
			setCond(&a.Status.Conditions, a.Generation, conditionReady, true, reasonReady, "")
			a.Status.UsedGeneration = a.Generation
		}
		objs = append(objs, a)
	}
	f := &testFixture{T: t, m: &fakeTests{count: map[string]monitoring.Deliveries{}}, now: time.Unix(1_800_000_000, 0)}
	f.cl = fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).WithStatusSubresource(&kurnikv1.AlertReceiver{}).Build()
	f.r = &AlertTestReconciler{Client: f.cl, Mimir: f.m, Now: func() time.Time { return f.now }}
	return f
}

func (f *testFixture) get(name string) *kurnikv1.AlertReceiver {
	f.Helper()
	var a kurnikv1.AlertReceiver
	if err := f.cl.Get(context.Background(), client.ObjectKey{Namespace: "tenant-team-a", Name: name}, &a); err != nil {
		f.Fatal(err)
	}
	return &a
}

// look reconciles after some time and returns the reason of TestDelivered.
func (f *testFixture) look(name string, after time.Duration) (string, ctrl.Result) {
	f.Helper()
	f.now = f.now.Add(after)
	res, err := f.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "tenant-team-a", Name: name}})
	if err != nil {
		f.Fatal(err)
	}
	a := f.get(name)
	if meta.FindStatusCondition(a.Status.Conditions, conditionReady) == nil {
		f.Fatal("Ready is lost")
	}
	c := meta.FindStatusCondition(a.Status.Conditions, ConditionTestDelivered)
	if c == nil {
		return "", res
	}
	return c.Reason, res
}

func TestAlertTestDelivered(t *testing.T) {
	f := newTestFixture(t, hookTo("https://hooks.example.com/"), mailTo("mail", 0))
	f.m.count["team-a_u1/slack"] = monitoring.Deliveries{Total: 7, Failed: 3}
	if got, _ := f.look("hook", 0); got != reasonTestSending || len(f.m.sent) != 1 {
		t.Fatalf("%s, sent %v", got, f.m.sent)
	}
	// Mimir has not read the receiver yet: the same alert again.
	if got, _ := f.look("hook", testPoll); got != reasonTestSending || len(f.m.sent) != 2 || f.m.sent[0] != f.m.sent[1] {
		t.Fatalf("%s, sent %v", got, f.m.sent)
	}
	// Mail does not wait for a webhook.
	if got, _ := f.look("mail", 0); got != reasonTestSending || len(f.m.sent) != 3 {
		t.Fatalf("%s, sent %v", got, f.m.sent)
	}
	f.m.count["team-a_u1/slack"] = monitoring.Deliveries{Total: 9, Failed: 4}
	got, res := f.look("hook", testPoll)
	if got != reasonTestDelivered || res.RequeueAfter != 0 || f.get("hook").Status.LastTest != "1" || len(f.m.sent) != 3 {
		t.Fatalf("%s %+v, last %q, sent %v", got, res, f.get("hook").Status.LastTest, f.m.sent)
	}
	if got, res := f.look("hook", testPoll); got != reasonTestDelivered || res.RequeueAfter != 0 || len(f.m.sent) != 3 {
		t.Errorf("a test that is done goes on: %s %+v", got, res)
	}

	// The next test waits a minute.
	a := f.get("hook")
	a.Annotations[AnnotationTestAlert] = "2"
	if err := f.cl.Update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if _, res := f.look("hook", testPoll); res.RequeueAfter <= testPoll || len(f.m.sent) != 3 {
		t.Errorf("the next test does not wait: %+v, sent %v", res, f.m.sent)
	}
	if got, _ := f.look("hook", testPause); got != reasonTestSending || len(f.m.sent) != 4 || f.m.sent[3] == f.m.sent[0] {
		t.Errorf("%s, sent %v", got, f.m.sent)
	}
}

func TestAlertTestNotDelivered(t *testing.T) {
	f := newTestFixture(t, mailTo("mail", 0))
	f.look("mail", 0)
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 1, Failed: 1}
	if got, _ := f.look("mail", testPoll); got != reasonTestSending {
		t.Fatalf("one failure ends the test: %s", got)
	}
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 3, Failed: 3}
	if got, _ := f.look("mail", testRetries); got != reasonTestNotDelivered || len(f.m.sent) != 1 {
		t.Errorf("%s, sent %v", got, f.m.sent)
	}

	// Nothing heard at all.
	f = newTestFixture(t, mailTo("mail", 0))
	f.look("mail", 0)
	if got, _ := f.look("mail", testLimit); got != reasonTestNotDelivered {
		t.Error(got)
	}

	// A receiver that gets no alerts.
	off := mailTo("off", 0)
	setCond(&off.Status.Conditions, off.Generation, conditionReady, false, ReasonMailServerMissing, "")
	f = newTestFixture(t, off)
	if got, _ := f.look("off", 0); got != reasonTestNotReady || len(f.m.sent) != 0 || f.get("off").Status.LastTest != "1" {
		t.Errorf("%s, sent %v", got, f.m.sent)
	}
}

// Mimir counts by kind, so two receivers of a kind are tested one by one.
func TestAlertTestOneOfAKind(t *testing.T) {
	f := newTestFixture(t, mailTo("one", 0), mailTo("two", 0))
	f.look("one", 0)
	if got, res := f.look("two", testPoll); got != "" || res.RequeueAfter != testPoll || len(f.m.sent) != 1 {
		t.Fatalf("%q %+v, sent %v", got, res, f.m.sent)
	}
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 1}
	if got, _ := f.look("one", testPoll); got != reasonTestDelivered {
		t.Fatal(got)
	}
	if got, _ := f.look("two", testPoll); got != reasonTestSending || len(f.m.sent) != 2 {
		t.Fatalf("%s, sent %v", got, f.m.sent)
	}
	// A receiver deleted in its test does not hold the others up for ever.
	one := f.get("one")
	one.Annotations[AnnotationTestAlert] = "2"
	if err := f.cl.Update(context.Background(), one); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.look("one", testLimit+2*testPoll); got != reasonTestSending || len(f.m.sent) != 3 {
		t.Errorf("%s, sent %v", got, f.m.sent)
	}
	if c := meta.FindStatusCondition(f.get("one").Status.Conditions, ConditionTestDelivered); c.Status != metav1.ConditionUnknown {
		t.Errorf("condition %+v", c)
	}
}
