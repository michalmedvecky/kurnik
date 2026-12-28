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
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

const (
	// AnnotationTestAlert on an AlertReceiver asks for a test alert. Every new
	// value asks once; the time is a good one.
	AnnotationTestAlert = "kurnik.run/test-alert"
	// ConditionTestDelivered says what became of it.
	ConditionTestDelivered = "TestDelivered"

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
	// testPause is the least time from the end of a test to the next one of the
	// receiver, so that nobody is flooded.
	testPause = time.Minute
)

// MimirTests sends test alerts and counts what is delivered.
type MimirTests interface {
	SendTestAlert(ctx context.Context, tenant, receiver, id string, now time.Time) error
	Deliveries(ctx context.Context, tenant, integration string) (monitoring.Deliveries, error)
}

// AlertTestReconciler sends an AlertReceiver the test alert its owner asks for
// with AnnotationTestAlert, and says whether it arrived. Mimir counts what it
// delivers by tenant and kind of receiver only, so a tenant has one test of a
// kind at a time; an alert that fires just then can still be taken for the
// test.
type AlertTestReconciler struct {
	client.Client
	Mimir MimirTests
	Now   func() time.Time

	mu sync.Mutex
	// running are the tests under way, by tenant and kind. After a restart of
	// the operator a test starts again.
	running map[string]*alertTest
}

type alertTest struct {
	uid     types.UID
	request string
	started time.Time
	before  monitoring.Deliveries
	// failing is when the first failed delivery was seen.
	failing time.Time
}

// Reconcile starts a test or looks at the one under way.
func (r *AlertTestReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var a kurnikv1.AlertReceiver
	if err := r.Get(ctx, req.NamespacedName, &a); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	request := a.Annotations[AnnotationTestAlert]
	if request == "" || request == a.Status.LastTest || !a.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	now := r.Now()
	last := meta.FindStatusCondition(a.Status.Conditions, ConditionTestDelivered)
	if last != nil && last.Status != metav1.ConditionUnknown {
		if wait := last.LastTransitionTime.Add(testPause).Sub(now); wait > 0 && wait <= testPause {
			return ctrl.Result{RequeueAfter: wait}, nil
		}
	}
	ready := meta.FindStatusCondition(a.Status.Conditions, conditionReady)
	if ready == nil || ready.ObservedGeneration != a.Generation {
		return ctrl.Result{RequeueAfter: testPoll}, nil // AlertReceiverReconciler is not there yet
	}
	if !inUse(&a) {
		return ctrl.Result{}, r.finish(ctx, &a, "", request, metav1.ConditionFalse, reasonTestNotReady,
			"No test was sent, because the receiver is not Ready. Its condition Ready says why.")
	}
	tenantName, _ := tenantNameOf(a.Namespace)
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	id := MonitoringTenantID(&t)
	kind := monitoring.Integration(a.Spec.Email != nil, a.Spec.Webhook != nil && a.Spec.Webhook.Format == kurnikv1.WebhookSlack)
	count, err := r.Mimir.Deliveries(ctx, id, kind)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "a test alert waits for Mimir")
		return ctrl.Result{RequeueAfter: testPoll}, nil
	}

	key := id + "/" + kind
	test, mine := r.claim(key, &alertTest{uid: a.UID, request: request, started: now, before: count})
	if !mine {
		return ctrl.Result{RequeueAfter: testPoll}, nil
	}
	if last == nil || last.Status != metav1.ConditionUnknown {
		if err := r.set(ctx, &a, metav1.ConditionUnknown, reasonTestSending, "The test alert is being sent."); err != nil {
			return ctrl.Result{}, err
		}
	}
	if count.Total < test.before.Total { // Mimir restarted
		test.before = monitoring.Deliveries{}
	}
	tried, failed := count.Total-test.before.Total, count.Failed-test.before.Failed
	if tried > 0 && tried == failed && test.failing.IsZero() {
		test.failing = now
	}
	switch {
	case tried > failed:
		return ctrl.Result{}, r.finish(ctx, &a, key, request, metav1.ConditionTrue, reasonTestDelivered, "The other side took the test alert.")
	case !test.failing.IsZero() && now.Sub(test.failing) >= testRetries:
		return ctrl.Result{}, r.finish(ctx, &a, key, request, metav1.ConditionFalse, reasonTestNotDelivered, notDelivered(&a))
	case now.Sub(test.started) >= testLimit:
		return ctrl.Result{}, r.finish(ctx, &a, key, request, metav1.ConditionFalse, reasonTestNotDelivered,
			"The test alert was not sent in time. Try again; if this stays, tell the platform's administrator.")
	}
	if tried == 0 {
		if err := r.Mimir.SendTestAlert(ctx, id, a.Name, testID(&a, request), test.started); err != nil {
			// Until Mimir answers; testLimit ends it.
			ctrl.LoggerFrom(ctx).Error(err, "sending a test alert")
		}
	}
	return ctrl.Result{RequeueAfter: testPoll}, nil
}

// testID tells one test from another in Alertmanager. The request is the
// tenant's own text.
func testID(a *kurnikv1.AlertReceiver, request string) string {
	sum := sha256.Sum256([]byte(string(a.UID) + "/" + request))
	return hex.EncodeToString(sum[:8])
}

func notDelivered(a *kurnikv1.AlertReceiver) string {
	if a.Spec.Email != nil {
		return "The installation's mail server did not take the test alert. Check the addresses; if they are right, ask the " +
			"platform's administrator to check the mail server."
	}
	return "The webhook did not take the test alert: its server refused it, did not answer, has a certificate that no public CA " +
		"signed, or is at an address that kurnik does not connect to, such as one in a private network. Check the address."
}

// claim gives the running test of a kind when it is this one, starts this one
// when none runs, and says no to any other.
func (r *AlertTestReconciler) claim(key string, want *alertTest) (*alertTest, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.running[key]
	if now != nil && now.uid == want.uid && now.request == want.request {
		return now, true
	}
	// An older one is of a receiver that is gone.
	if now != nil && want.started.Sub(now.started) < testLimit+2*testPoll {
		return nil, false
	}
	if r.running == nil {
		r.running = map[string]*alertTest{}
	}
	r.running[key] = want
	return want, true
}

func (r *AlertTestReconciler) release(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, key)
}

// finish writes how the test ended, and only then lets go of it: when the write
// fails, the next look comes to the same end.
func (r *AlertTestReconciler) finish(ctx context.Context, a *kurnikv1.AlertReceiver, key, request string,
	status metav1.ConditionStatus, reason, message string) error {
	was := a.DeepCopy()
	a.Status.LastTest = request
	if err := r.patch(ctx, was, a, status, reason, message); err != nil {
		return err
	}
	r.release(key)
	return nil
}

func (r *AlertTestReconciler) set(ctx context.Context, a *kurnikv1.AlertReceiver, status metav1.ConditionStatus, reason, message string) error {
	return r.patch(ctx, a.DeepCopy(), a, status, reason, message)
}

func (r *AlertTestReconciler) patch(ctx context.Context, was, a *kurnikv1.AlertReceiver, status metav1.ConditionStatus,
	reason, message string) error {
	meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: ConditionTestDelivered, Status: status, Reason: reason,
		Message: message, ObservedGeneration: a.Generation, LastTransitionTime: metav1.NewTime(r.Now())})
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
			return ok && a.Annotations[AnnotationTestAlert] != "" && a.Annotations[AnnotationTestAlert] != a.Status.LastTest
		}))).
		Complete(r)
}
