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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

const (
	// AnnotationTestAlert on an AlertReceiver asks for a test alert. Every new
	// value asks once; the time is a good one.
	AnnotationTestAlert = "kurnik.run/test-alert"
	// MaxTestAlertValue is how long its value may be.
	MaxTestAlertValue = 64
	// ConditionTestDelivered says what became of it.
	ConditionTestDelivered = "TestDelivered"

	reasonTestWaiting      = "Waiting"
	reasonTestSending      = "Sending"
	reasonTestDelivered    = "Delivered"
	reasonTestNotDelivered = "NotDelivered"
	reasonTestNotReady     = "NotReady"

	// testPoll is how often a test under way is looked at.
	testPoll = 5 * time.Second
	// testRetries is how long a test goes on when every try fails:
	// Alertmanager tries again by itself.
	testRetries = 20 * time.Second
	// testLimit ends a test of which nothing was heard. Mimir reads a new
	// receiver within about 15 seconds.
	testLimit = 90 * time.Second
	// testPause is the least time between the starts of two tests of a tenant,
	// so that nobody is flooded.
	testPause = time.Minute
	// testQuiet is that time after a test that was not delivered: until then
	// Alertmanager can still try, which would count for the next one.
	testQuiet = monitoring.TestAlertFor + 30*time.Second
)

// MimirTests sends test alerts and counts what is delivered.
type MimirTests interface {
	SendTestAlert(ctx context.Context, tenant, receiver, id string, started time.Time) error
	Deliveries(ctx context.Context, tenant, integration string) (monitoring.Deliveries, error)
}

// AlertTestReconciler sends an AlertReceiver the test alert its owner asks for
// with AnnotationTestAlert, and says whether it arrived. Mimir counts what it
// delivers by tenant and kind of receiver only, so a tenant has one test at a
// time; a real alert that goes out just then can still be taken for the test.
type AlertTestReconciler struct {
	client.Client
	Mimir MimirTests
	Now   func() time.Time

	mu sync.Mutex
	// tests has the last test of each tenant, under way or done. It outlives
	// the receiver, so making it again does not make the next test sooner.
	// After a restart of the operator a test starts again, as a new alert.
	tests map[string]*alertTest
}

// alertTest is one test. Another request, or another address, is another test.
type alertTest struct {
	uid        types.UID
	generation int64
	request    string

	id      string
	started time.Time
	before  *monitoring.Deliveries
	// failing is when the first failed delivery was seen.
	failing time.Time
	// next is when another test may start.
	next time.Time
	done bool
}

// Reconcile starts a test or looks at the one under way.
func (r *AlertTestReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var a kurnikv1.AlertReceiver
	if err := r.Get(ctx, req.NamespacedName, &a); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !a.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if !testAsked(&a) {
		if testPending(&a) { // the request was taken back
			was := a.DeepCopy()
			meta.RemoveStatusCondition(&a.Status.Conditions, ConditionTestDelivered)
			return ctrl.Result{}, r.patch(ctx, was, &a)
		}
		return ctrl.Result{}, nil
	}
	ready := meta.FindStatusCondition(a.Status.Conditions, conditionReady)
	if ready == nil || ready.ObservedGeneration != a.Generation ||
		(!inUse(&a) && (ready.Reason == ReasonAddressCheckNotReady || ready.Reason == ReasonNotWritten)) {
		return r.wait(ctx, &a, "The test waits until the receiver is Ready.")
	}
	if !inUse(&a) {
		return ctrl.Result{}, r.end(ctx, &a, nil, metav1.ConditionFalse, reasonTestNotReady,
			"There is no test, because the receiver is not Ready. Its condition Ready says why.")
	}
	tenantName, _ := tenantNameOf(a.Namespace)
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	tenant := MonitoringTenantID(&t)
	test, err := r.claim(ctx, tenant, &a)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case test == nil:
		return r.wait(ctx, &a, "The test waits for its turn: a tenant has one at a time, and at most one a minute.")
	case test.done: // an old copy of the receiver, or a value used again
		return ctrl.Result{RequeueAfter: testPoll}, nil
	}
	return r.look(ctx, &a, tenant, test)
}

// look sends the test, or sees what became of it.
func (r *AlertTestReconciler) look(ctx context.Context, a *kurnikv1.AlertReceiver, tenant string, test *alertTest) (ctrl.Result, error) {
	now := r.Now()
	kind := monitoring.Integration(a.Spec.Email != nil, a.Spec.Webhook != nil && a.Spec.Webhook.Format == kurnikv1.WebhookSlack)
	count, err := r.Mimir.Deliveries(ctx, tenant, kind)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "a test alert waits for Mimir")
	}
	var tried, failed int64
	if err == nil {
		if test.before == nil {
			test.before = &count
		}
		if count.Total < test.before.Total { // Mimir restarted
			test.before = &monitoring.Deliveries{}
		}
		tried, failed = count.Total-test.before.Total, count.Failed-test.before.Failed
	}
	if tried > 0 && tried == failed && test.failing.IsZero() {
		test.failing = now
	}
	switch {
	case tried > failed:
		return ctrl.Result{}, r.end(ctx, a, test, metav1.ConditionTrue, reasonTestDelivered, "The other side took the test alert.")
	case !test.failing.IsZero() && now.Sub(test.failing) >= testRetries:
		return ctrl.Result{}, r.end(ctx, a, test, metav1.ConditionFalse, reasonTestNotDelivered, notDelivered(a))
	case now.Sub(test.started) >= testLimit:
		return ctrl.Result{}, r.end(ctx, a, test, metav1.ConditionFalse, reasonTestNotDelivered,
			"The test alert was not sent in time. Try again; if this stays, tell the platform's administrator.")
	}
	if tried == 0 && test.before != nil {
		if err := r.Mimir.SendTestAlert(ctx, tenant, a.Name, test.id, test.started); err != nil {
			// Until Mimir answers; testLimit ends it.
			ctrl.LoggerFrom(ctx).Error(err, "sending a test alert")
		}
	}
	return ctrl.Result{RequeueAfter: testPoll}, r.pending(ctx, a, reasonTestSending, "The test alert is being sent.")
}

// testAsked says whether the receiver's owner asks for a test that did not end.
func testAsked(a *kurnikv1.AlertReceiver) bool {
	request := a.Annotations[AnnotationTestAlert]
	return request != "" && request != a.Status.LastTest
}

// testPending says whether the status tells of a test that did not end.
func testPending(a *kurnikv1.AlertReceiver) bool {
	c := meta.FindStatusCondition(a.Status.Conditions, ConditionTestDelivered)
	return c != nil && c.Status == metav1.ConditionUnknown
}

func notDelivered(a *kurnikv1.AlertReceiver) string {
	if a.Spec.Email != nil {
		return "The installation's mail server did not take the test alert. Check the addresses; if they are right, ask the " +
			"platform's administrator to check the mail server."
	}
	return "The webhook did not take the test alert: its server refused it, did not answer, has a certificate that no public CA " +
		"signed, or is at an address that kurnik does not connect to, such as one in a private network. Check the address."
}

// claim gives the tenant's test when it is the one the receiver asks for, or
// starts that one when it may; nil while another holds it up.
func (r *AlertTestReconciler) claim(ctx context.Context, tenant string, a *kurnikv1.AlertReceiver) (*alertTest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	request, now := a.Annotations[AnnotationTestAlert], r.Now()
	last := r.tests[tenant]
	if last != nil && last.uid == a.UID && last.request == request && last.generation == a.Generation &&
		(!last.done || now.Before(last.next)) {
		return last, nil
	}
	if last != nil && now.Before(last.next) {
		return nil, nil
	}
	if last == nil {
		busy, err := r.busyBefore(ctx, a, now)
		if busy || err != nil {
			return nil, err
		}
	}
	if r.tests == nil {
		r.tests = map[string]*alertTest{}
	}
	for id, test := range r.tests { // of tenants that are gone, too
		if now.After(test.next) {
			delete(r.tests, id)
		}
	}
	// The time makes it another alert than one from before a restart, which
	// Alertmanager would not send again.
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%d", a.UID, request, now.UnixNano()))
	test := &alertTest{uid: a.UID, generation: a.Generation, request: request,
		id: hex.EncodeToString(sum[:8]), started: now, next: now.Add(testQuiet)}
	r.tests[tenant] = test
	return test, nil
}

// busyBefore says whether another receiver of the tenant had its test only just
// now, from the status, as after a restart of the operator nothing else tells.
func (r *AlertTestReconciler) busyBefore(ctx context.Context, a *kurnikv1.AlertReceiver, now time.Time) (bool, error) {
	var list kurnikv1.AlertReceiverList
	if err := r.List(ctx, &list, client.InNamespace(a.Namespace)); err != nil {
		return false, err
	}
	for i := range list.Items {
		c := meta.FindStatusCondition(list.Items[i].Status.Conditions, ConditionTestDelivered)
		if c == nil || list.Items[i].UID == a.UID {
			continue
		}
		if c.Reason != reasonTestWaiting && c.Reason != reasonTestNotReady && now.Before(c.LastTransitionTime.Add(testQuiet)) {
			return true, nil
		}
	}
	return false, nil
}

// wait says why the test does not start yet.
func (r *AlertTestReconciler) wait(ctx context.Context, a *kurnikv1.AlertReceiver, message string) (ctrl.Result, error) {
	return ctrl.Result{RequeueAfter: testPoll}, r.pending(ctx, a, reasonTestWaiting, message)
}

func (r *AlertTestReconciler) pending(ctx context.Context, a *kurnikv1.AlertReceiver, reason, message string) error {
	was := a.DeepCopy()
	if !r.setTest(a, metav1.ConditionUnknown, reason, message) {
		return nil
	}
	return r.patch(ctx, was, a)
}

// end writes how the test ended. It is done only then: when the write fails,
// the next look comes to the same end.
func (r *AlertTestReconciler) end(ctx context.Context, a *kurnikv1.AlertReceiver, test *alertTest,
	status metav1.ConditionStatus, reason, message string) error {
	was := a.DeepCopy()
	a.Status.LastTest = a.Annotations[AnnotationTestAlert]
	// Its time is that of this test, also when the last one ended the same way.
	meta.RemoveStatusCondition(&a.Status.Conditions, ConditionTestDelivered)
	r.setTest(a, status, reason, message)
	if err := r.patch(ctx, was, a); err != nil {
		return err
	}
	if test != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		test.done = true
		if status == metav1.ConditionTrue {
			test.next = test.started.Add(testPause)
		}
	}
	return nil
}

func (r *AlertTestReconciler) setTest(a *kurnikv1.AlertReceiver, status metav1.ConditionStatus, reason, message string) bool {
	return meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: ConditionTestDelivered, Status: status,
		Reason: reason, Message: message, ObservedGeneration: a.Generation, LastTransitionTime: metav1.NewTime(r.Now())})
}

func (r *AlertTestReconciler) patch(ctx context.Context, was, a *kurnikv1.AlertReceiver) error {
	// The list of conditions is replaced as a whole, and AlertReceiverReconciler
	// writes one too: whoever read an old object tries again.
	err := r.Status().Patch(ctx, a, client.MergeFromWithOptions(was, client.MergeFromWithOptimisticLock{}))
	if err = client.IgnoreNotFound(err); err != nil {
		return fmt.Errorf("writing the state of a test alert: %w", err)
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *AlertTestReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("alert-test").
		// Status changes too: a new receiver is tested once it is in use.
		For(&kurnikv1.AlertReceiver{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
			a, ok := o.(*kurnikv1.AlertReceiver)
			return ok && (testAsked(a) || testPending(a))
		}))).
		// One tenant's tests do not hold up another's while Mimir is slow.
		WithOptions(controller.Options{MaxConcurrentReconciles: 4}).
		Complete(r)
}
