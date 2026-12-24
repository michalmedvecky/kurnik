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
	"strconv"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// handoverMachine is a Machine with the hook, with the given label value and
// being deleted or not.
func handoverMachine(label string, hook, deleting bool) *unstructured.Unstructured {
	m := newMachine()
	m.SetNamespace("tenant-a")
	m.SetName("web-1")
	m.SetFinalizers([]string{"machine.cluster.x-k8s.io"})
	m.SetAnnotations(map[string]string{"other": "kept"})
	if hook {
		m.SetAnnotations(map[string]string{"other": "kept", AnnotationAddressHook: ""})
	}
	m.SetLabels(map[string]string{LabelClusterName: "web"})
	if label != "" {
		m.SetLabels(map[string]string{LabelClusterName: "web", LabelNodeLeaving: label})
	}
	if deleting {
		now := metav1.Now()
		m.SetDeletionTimestamp(&now)
	}
	return m
}

func TestAddressHandover(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name           string
		label          string
		hook, deleting bool
		wantLabel      string
		wantHook       bool
		wantRequeue    time.Duration
	}{
		{name: "a running machine is left alone", hook: true, wantHook: true},
		{name: "a class without the hook is left alone", deleting: true},
		{name: "a deleted machine is labelled and held", hook: true, deleting: true,
			wantLabel: "1800000000", wantHook: true, wantRequeue: 11 * time.Second},
		{name: "it is held until the time is up", label: "1799999996", hook: true, deleting: true,
			wantLabel: "1799999996", wantHook: true, wantRequeue: 6 * time.Second},
		{name: "then its drain can begin", label: "1799999990", hook: true, deleting: true,
			wantLabel: "1799999990"},
		{name: "a time in the future does not hold it for long", label: "1900000000", hook: true, deleting: true,
			wantLabel: "1800000000", wantHook: true, wantRequeue: 11 * time.Second},
		{name: "an unreadable time starts the wait anew", label: "soon", hook: true, deleting: true,
			wantLabel: "1800000000", wantHook: true, wantRequeue: 11 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := handoverMachine(tc.label, tc.hook, tc.deleting)
			key := client.ObjectKeyFromObject(m)
			c := fake.NewClientBuilder().WithObjects(m).Build()
			r := &AddressHandoverReconciler{Client: c, Recorder: record.NewFakeRecorder(5),
				Now: func() time.Time { return now }}
			res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
			if err != nil {
				t.Fatal(err)
			}
			if res.RequeueAfter != tc.wantRequeue {
				t.Errorf("requeue after %s, want %s", res.RequeueAfter, tc.wantRequeue)
			}
			got := newMachine()
			if err := c.Get(t.Context(), key, got); err != nil {
				t.Fatal(err)
			}
			if l := got.GetLabels()[LabelNodeLeaving]; l != tc.wantLabel {
				t.Errorf("label %q, want %q", l, tc.wantLabel)
			}
			if _, hook := got.GetAnnotations()[AnnotationAddressHook]; hook != tc.wantHook {
				t.Errorf("hook present: %t, want %t", hook, tc.wantHook)
			}
			if got.GetAnnotations()["other"] != "kept" || got.GetLabels()[LabelClusterName] != "web" {
				t.Errorf("other metadata changed: %v %v", got.GetAnnotations(), got.GetLabels())
			}
		})
	}
}

// Nothing happens while the cluster or the machine is paused: Cluster API
// would not copy the label to the node, and the time would pass unused.
func TestAddressHandoverPaused(t *testing.T) {
	cluster := func(paused bool) *unstructured.Unstructured {
		c := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"paused": paused}}}
		c.SetGroupVersionKind(gvkCluster)
		c.SetNamespace("tenant-a")
		c.SetName("web")
		return c
	}
	pausedMachine := handoverMachine("", true, true)
	ann := pausedMachine.GetAnnotations()
	ann[annotationCAPIPaused] = ""
	pausedMachine.SetAnnotations(ann)
	for name, tc := range map[string]struct {
		cluster, machine *unstructured.Unstructured
		wantLabel        bool
	}{
		"paused cluster":  {cluster(true), handoverMachine("", true, true), false},
		"paused machine":  {cluster(false), pausedMachine, false},
		"running cluster": {cluster(false), handoverMachine("", true, true), true},
	} {
		t.Run(name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithObjects(tc.cluster, tc.machine).Build()
			r := &AddressHandoverReconciler{Client: c, Recorder: record.NewFakeRecorder(1)}
			key := client.ObjectKeyFromObject(tc.machine)
			res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
			if err != nil || res.RequeueAfter == 0 {
				t.Fatalf("got %v %v, want to look again later", res, err)
			}
			got := newMachine()
			if err := c.Get(t.Context(), key, got); err != nil {
				t.Fatal(err)
			}
			if _, found := got.GetLabels()[LabelNodeLeaving]; found != tc.wantLabel {
				t.Errorf("labelled: %t, want %t", found, tc.wantLabel)
			}
		})
	}
}

// The hand-over waits for the cluster's other workers: a node that has just
// joined can take an address before it answers for it.
func TestAddressHandoverWaitsForOthers(t *testing.T) {
	deleted := time.Unix(1_800_000_000, 0)
	other := func(name, cluster, node, ready string, since time.Time) *unstructured.Unstructured {
		m := newMachine()
		m.SetNamespace("tenant-a")
		m.SetName(name)
		m.SetLabels(map[string]string{LabelClusterName: cluster})
		status := map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": "2020-01-01T00:00:00Z"},
			map[string]any{"type": "NodeReady", "status": ready, "lastTransitionTime": since.UTC().Format(time.RFC3339)},
		}}
		if node != "" {
			status["nodeRef"] = map[string]any{"name": node}
		}
		m.Object["status"] = status
		return m
	}
	// settled is a worker that may take addresses since the given time.
	settled := func(m *unstructured.Unstructured, at time.Time) *unstructured.Unstructured {
		labels := m.GetLabels()
		labels[LabelNodeSettled] = strconv.FormatInt(at.Unix(), 10)
		m.SetLabels(labels)
		return m
	}
	fresh := func(name string) *unstructured.Unstructured {
		return other(name, "web", name, "True", deleted.Add(-20*time.Second))
	}
	controlPlane := fresh("web-cp")
	controlPlane.SetLabels(map[string]string{LabelClusterName: "web", labelCAPIControlPlane: ""})
	leaving := fresh("web-3")
	leaving.SetFinalizers([]string{"machine.cluster.x-k8s.io"})
	at := metav1.NewTime(deleted)
	leaving.SetDeletionTimestamp(&at)
	for name, tc := range map[string]struct {
		other     *unstructured.Unstructured
		after     time.Duration
		dead      bool
		wantLabel bool
	}{
		"a worker settled for long":     {settled(fresh("web-2"), deleted.Add(-time.Hour)), 0, false, true},
		"a fresh worker":                {fresh("web-2"), time.Minute, false, false},
		"a worker that settled now":     {settled(fresh("web-2"), deleted), 9 * time.Second, false, false},
		"a worker that settled in time": {settled(fresh("web-2"), deleted), 10 * time.Second, false, true},
		"a worker not ready": {
			settled(other("web-2", "web", "n", "False", deleted), deleted.Add(-time.Hour)), time.Minute, false, false},
		"one that never gets ready does not block": {
			other("web-2", "web", "n", "False", deleted.Add(-time.Hour)), maxSettleWait, false, true},
		"a machine without a node":    {other("web-2", "web", "", "Unknown", deleted), 0, false, true},
		"a control-plane node":        {controlPlane, 0, false, true},
		"another leaving worker":      {leaving, 0, false, true},
		"another cluster's worker":    {other("db-1", "db", "n", "True", deleted), 0, false, true},
		"a dead node, a fresh worker": {fresh("web-2"), 0, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			m := handoverMachine("", true, true)
			m.SetDeletionTimestamp(&at)
			ready := "True"
			if tc.dead {
				ready = "Unknown"
			}
			m.Object["status"] = other("", "", "n", ready, deleted.Add(-time.Hour)).Object["status"]
			c := fake.NewClientBuilder().WithObjects(m, tc.other).Build()
			r := &AddressHandoverReconciler{Client: c, Recorder: record.NewFakeRecorder(1),
				Now: func() time.Time { return deleted.Add(tc.after) }}
			key := client.ObjectKeyFromObject(m)
			res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
			if err != nil || res.RequeueAfter == 0 {
				t.Fatalf("got %v %v, want to look again later", res, err)
			}
			got := newMachine()
			if err := c.Get(t.Context(), key, got); err != nil {
				t.Fatal(err)
			}
			if _, found := got.GetLabels()[LabelNodeLeaving]; found != tc.wantLabel {
				t.Errorf("labelled: %t, want %t", found, tc.wantLabel)
			}
		})
	}
}

// A worker gets the label that lets it announce addresses when its network has
// had time to come up, or at once when no other can announce.
func TestWorkerSettles(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	worker := func(name, ready string, readyFor time.Duration, labels ...string) *unstructured.Unstructured {
		m := newMachine()
		m.SetNamespace("tenant-a")
		m.SetName(name)
		l := map[string]string{LabelClusterName: "web"}
		for _, k := range labels {
			l[k] = "1790000000"
		}
		m.SetLabels(l)
		m.Object["status"] = map[string]any{"nodeRef": map[string]any{"name": name}, "conditions": []any{map[string]any{
			"type": "NodeReady", "status": ready, "lastTransitionTime": now.Add(-readyFor).UTC().Format(time.RFC3339)}}}
		return m
	}
	deleting := func(m *unstructured.Unstructured) *unstructured.Unstructured {
		m.SetFinalizers([]string{"machine.cluster.x-k8s.io"})
		at := metav1.NewTime(now)
		m.SetDeletionTimestamp(&at)
		return m
	}
	settled := worker("web-2", "True", time.Hour, LabelNodeSettled)
	web := &unstructured.Unstructured{}
	web.SetGroupVersionKind(gvkCluster)
	web.SetNamespace("tenant-a")
	web.SetName("web")
	for name, tc := range map[string]struct {
		m, other *unstructured.Unstructured
		want     bool
		again    time.Duration
	}{
		"ready for long":                         {worker("web-1", "True", 45*time.Second), settled, true, 0},
		"Cilium is not done":                     {worker("starting", "True", 239*time.Second), settled, false, settlePoll},
		"Cilium never answers":                   {worker("starting", "True", 4*time.Minute), settled, true, 0},
		"Cilium is not done on the only one":     {worker("starting", "True", time.Minute), worker("web-2", "Unknown", time.Hour, LabelNodeSettled), true, 0},
		"just joined":                            {worker("web-1", "True", 44*time.Second), settled, false, settlePoll},
		"not ready":                              {worker("web-1", "False", time.Hour), settled, false, 0},
		"the first of the cluster":               {worker("web-1", "True", time.Second), worker("web-2", "True", time.Second), true, 0},
		"the other holds the addresses still":    {worker("web-1", "True", time.Second), deleting(settled.DeepCopy()), false, settlePoll},
		"the other gives them up":                {worker("web-1", "True", time.Second), deleting(worker("web-2", "True", time.Hour, LabelNodeSettled, LabelNodeLeaving)), true, 0},
		"the other is dead":                      {worker("web-1", "True", time.Second), worker("web-2", "Unknown", time.Hour, LabelNodeSettled), true, 0},
		"a control-plane node announces nothing": {worker("web-1", "True", time.Hour, labelCAPIControlPlane), settled, false, 0},
		"a machine being deleted":                {deleting(worker("web-1", "True", time.Hour)), settled, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithObjects(tc.m, tc.other, web).Build()
			r := &AddressHandoverReconciler{Client: c, Recorder: record.NewFakeRecorder(1), Now: func() time.Time { return now },
				NetworkUp: func(_ context.Context, c *unstructured.Unstructured, node string) error {
					if c.GetName() != "web" || node == "starting" {
						return errors.New("no answer")
					}
					return nil
				}}
			key := client.ObjectKeyFromObject(tc.m)
			res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
			if err != nil || res.RequeueAfter != tc.again {
				t.Fatalf("got %v %v, want to look again in %s", res, err, tc.again)
			}
			got := newMachine()
			if err := c.Get(t.Context(), key, got); err != nil {
				t.Fatal(err)
			}
			if _, found := got.GetLabels()[LabelNodeSettled]; found != tc.want {
				t.Errorf("labelled: %t, want %t", found, tc.want)
			}
		})
	}
}

// A machine that is gone, for example after a forced deletion, is no error.
func TestAddressHandoverMachineGone(t *testing.T) {
	r := &AddressHandoverReconciler{Client: fake.NewClientBuilder().Build(), Recorder: record.NewFakeRecorder(1)}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "a", Name: "b"}}); err != nil {
		t.Fatal(err)
	}
}
