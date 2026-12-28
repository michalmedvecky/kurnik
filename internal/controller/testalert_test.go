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
	err   error
}

func (m *fakeTests) SendTestAlert(_ context.Context, tenant, receiver, id string, _ time.Time) error {
	m.sent = append(m.sent, tenant+" "+receiver+" "+id)
	return nil
}

func (m *fakeTests) Deliveries(_ context.Context, tenant, integration string) (monitoring.Deliveries, error) {
	return m.count[tenant+"/"+integration], m.err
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

// want reconciles after some time and checks the reason of TestDelivered and how
// many alerts were sent by then.
func (f *testFixture) want(name string, after time.Duration, reason string, sent int) {
	f.Helper()
	f.now = f.now.Add(after)
	key := client.ObjectKey{Namespace: "tenant-team-a", Name: name}
	res, err := f.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
	if err != nil {
		f.Fatal(err)
	}
	a := f.get(name)
	if meta.FindStatusCondition(a.Status.Conditions, conditionReady) == nil {
		f.Error("Ready is lost")
	}
	got, unknown := "", false
	if c := meta.FindStatusCondition(a.Status.Conditions, ConditionTestDelivered); c != nil {
		got, unknown = c.Reason, c.Status == metav1.ConditionUnknown
	}
	if got != reason || len(f.m.sent) != sent {
		f.Fatalf("%s, want %q; sent %v, want %d", got, reason, f.m.sent, sent)
	}
	// Whoever has no result yet is looked at again.
	if pending := reason == reasonTestWaiting || reason == reasonTestSending; unknown != pending || (res.RequeueAfter > 0) != pending {
		f.Errorf("%s: unknown %v, again after %v", got, unknown, res.RequeueAfter)
	}
}

// change is what the receiver's owner does.
func (f *testFixture) change(name string, how func(*kurnikv1.AlertReceiver)) {
	f.Helper()
	a := f.get(name)
	how(a)
	if err := f.cl.Update(context.Background(), a); err != nil {
		f.Fatal(err)
	}
}

func ask(value string) func(*kurnikv1.AlertReceiver) {
	return func(a *kurnikv1.AlertReceiver) { a.Annotations = map[string]string{AnnotationTestAlert: value} }
}

func TestAlertTestDelivered(t *testing.T) {
	f := newTestFixture(t, hookTo("https://hooks.example.com/"), mailTo("mail", 0))
	f.m.count["team-a_u1/slack"] = monitoring.Deliveries{Total: 7, Failed: 3}
	f.want("hook", 0, reasonTestSending, 1)
	// Mimir has not read the receiver yet: the same alert again.
	f.want("hook", testPoll, reasonTestSending, 2)
	if f.m.sent[0] != f.m.sent[1] {
		t.Errorf("sent %v", f.m.sent)
	}
	// Another receiver waits for its turn, and says so.
	f.want("mail", 0, reasonTestWaiting, 2)
	f.m.count["team-a_u1/slack"] = monitoring.Deliveries{Total: 9, Failed: 4}
	f.want("hook", testPoll, reasonTestDelivered, 2)
	if got := f.get("hook").Status.LastTest; got != "1" {
		t.Errorf("last test %q", got)
	}
	f.want("hook", testPoll, reasonTestDelivered, 2) // it is over

	// A minute between two tests of the tenant.
	f.want("mail", 0, reasonTestWaiting, 2)
	f.change("hook", ask("2"))
	f.want("hook", 0, reasonTestWaiting, 2)
	f.want("mail", testPause, reasonTestSending, 3)
	f.want("hook", 0, reasonTestWaiting, 3)
}

// Making the receiver again does not make the next test sooner.
func TestAlertTestNoFlood(t *testing.T) {
	f := newTestFixture(t, mailTo("mail", 0))
	f.want("mail", 0, reasonTestSending, 1)
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 1}
	f.want("mail", testPoll, reasonTestDelivered, 1)
	a := f.get("mail")
	if err := f.cl.Delete(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	a.UID, a.ResourceVersion = "another", ""
	meta.RemoveStatusCondition(&a.Status.Conditions, ConditionTestDelivered)
	a.Status.LastTest = ""
	if err := f.cl.Create(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	f.want("mail", testPoll, reasonTestWaiting, 1)
	f.want("mail", testPause, reasonTestSending, 2)
}

func TestAlertTestNotDelivered(t *testing.T) {
	f := newTestFixture(t, mailTo("mail", 0), mailTo("two", 0))
	f.want("mail", 0, reasonTestSending, 1)
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 1, Failed: 1}
	f.want("mail", testPoll, reasonTestSending, 1) // one failure does not end it
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 3, Failed: 3}
	f.want("mail", testRetries, reasonTestNotDelivered, 1)
	// Alertmanager still tries the first one: that must not count for the second.
	f.want("two", testPause, reasonTestWaiting, 1)
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 5, Failed: 4}
	f.want("two", testQuiet-testPause, reasonTestSending, 2)
	f.want("two", testPoll, reasonTestSending, 3)

	// Nothing heard at all.
	f = newTestFixture(t, mailTo("mail", 0))
	f.want("mail", 0, reasonTestSending, 1)
	f.want("mail", testLimit, reasonTestNotDelivered, 1)

	// Mimir does not answer, and then starts from nothing.
	f = newTestFixture(t, mailTo("mail", 0))
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 9, Failed: 9}
	f.want("mail", 0, reasonTestSending, 1)
	f.m.err = errors.New("no answer")
	f.want("mail", testPoll, reasonTestSending, 2)
	f.m.err = nil
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 1}
	f.want("mail", testPoll, reasonTestDelivered, 2)
}

func TestAlertTestNotReady(t *testing.T) {
	notReady := func(reason string) *kurnikv1.AlertReceiver {
		a := mailTo("mail", 0)
		setCond(&a.Status.Conditions, a.Generation, conditionReady, false, reason, "")
		return a
	}
	f := newTestFixture(t, notReady(ReasonMailServerMissing))
	f.want("mail", 0, reasonTestNotReady, 0)
	if f.get("mail").Status.LastTest != "1" {
		t.Error("the request stays")
	}
	// This one passes by itself.
	f = newTestFixture(t, notReady(ReasonNotWritten))
	f.want("mail", 0, reasonTestWaiting, 0)
}

// After a restart another receiver does not take the tries of the one before for
// its own.
func TestAlertTestRestartOther(t *testing.T) {
	f := newTestFixture(t, mailTo("bad", 0), mailTo("good", 0))
	f.want("bad", 0, reasonTestSending, 1)
	f.want("good", 0, reasonTestWaiting, 1)
	f.r = &AlertTestReconciler{Client: f.cl, Mimir: f.m, Now: f.r.Now}
	f.want("good", testPoll, reasonTestWaiting, 1)
	f.want("bad", 0, reasonTestSending, 2) // goes on at once
	f.want("good", testQuiet, reasonTestSending, 3)
}

// A value used before asks again.
func TestAlertTestValueAgain(t *testing.T) {
	f := newTestFixture(t, mailTo("mail", 0))
	f.want("mail", 0, reasonTestSending, 1)
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 1}
	f.want("mail", testPoll, reasonTestDelivered, 1)
	a := f.get("mail")
	a.Status.LastTest = "other"
	if err := f.cl.Status().Update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	f.want("mail", testPause, reasonTestSending, 2)
}

func TestAlertTestChanged(t *testing.T) {
	// After a restart it is another alert: Alertmanager does not send the
	// same one twice.
	f := newTestFixture(t, mailTo("mail", 0))
	f.want("mail", 0, reasonTestSending, 1)
	f.r = &AlertTestReconciler{Client: f.cl, Mimir: f.m, Now: f.r.Now}
	f.want("mail", testPoll, reasonTestSending, 2)
	if f.m.sent[0] == f.m.sent[1] {
		t.Errorf("sent %v", f.m.sent)
	}

	// Another address: what the old one answers does not count.
	f.change("mail", func(a *kurnikv1.AlertReceiver) { a.Generation++ })
	f.want("mail", 0, reasonTestWaiting, 2) // Ready is of the old address
	a := f.get("mail")
	setCond(&a.Status.Conditions, a.Generation, conditionReady, true, reasonReady, "")
	a.Status.UsedGeneration = a.Generation
	if err := f.cl.Status().Update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	f.m.count["team-a_u1/email"] = monitoring.Deliveries{Total: 1}
	f.want("mail", testPoll, reasonTestWaiting, 2)
	f.want("mail", testQuiet, reasonTestSending, 3)

	// Taken back: the status does not say for ever that it is being sent.
	f.change("mail", func(a *kurnikv1.AlertReceiver) { a.Annotations = nil })
	f.want("mail", testPoll, "", 3)
}
