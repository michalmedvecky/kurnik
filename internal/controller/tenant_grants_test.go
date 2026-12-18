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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

type fakeGrants struct {
	plans   []proxmox.TenantPlan
	removed []proxmox.Grant
	err     error
}

func (f *fakeGrants) RemoveForeignGrants(_ context.Context, p proxmox.TenantPlan) ([]proxmox.Grant, error) {
	f.plans = append(f.plans, p)
	return f.removed, f.err
}

func grantsWorld(t *testing.T, px *fakeGrants) (*TenantGrantsReconciler, *record.FakeRecorder) {
	t.Helper()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	tenant.Spec.EnvironmentName = "lab"
	tenant.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "198.51.100.0/24", Gateway: "198.51.100.1"}}
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	env.Spec.Storage = []string{"san"}
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
		Data: map[string]string{"id": "x7k2p"}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tenant, env, inst).Build()
	rec := record.NewFakeRecorder(10)
	return &TenantGrantsReconciler{Client: cl, Recorder: rec,
		Proxmox: func(context.Context, *kurnikv1.ProxmoxEnvironment) (GrantAPI, error) { return px, nil }}, rec
}

func TestTenantGrantsRemovedAndReported(t *testing.T) {
	px := &fakeGrants{removed: []proxmox.Grant{{Path: "/vms/7101", Role: "PVEVMAdmin", Subject: "kurnik-x7k2p-team-b@pve!capmox"}}}
	r, rec := grantsWorld(t, px)
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: "team-a"}})
	if err != nil || res.RequeueAfter != GrantsResync {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if len(px.plans) != 1 || px.plans[0].Pool() != "kurnik-x7k2p-team-a" {
		t.Fatalf("plans %+v", px.plans)
	}
	ev := <-rec.Events
	if !strings.Contains(ev, ReasonForeignGrantRemoved) || !strings.Contains(ev, "PVEVMAdmin on /vms/7101 for kurnik-x7k2p-team-b@pve!capmox") ||
		!strings.Contains(ev, "Secret proxmox-capmox") {
		t.Errorf("event %q", ev)
	}
}

func TestTenantGrantsQuietWhenClean(t *testing.T) {
	px := &fakeGrants{}
	r, rec := grantsWorld(t, px)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: "team-a"}}); err != nil {
		t.Fatal(err)
	}
	if len(rec.Events) != 0 {
		t.Errorf("event without a removal: %q", <-rec.Events)
	}
	// A failure part way still reports what was removed.
	px.removed = []proxmox.Grant{{Path: "/pool/kurnik-x7k2p-team-a", Role: "PVEVMUser", Subject: "someone@pve"}}
	px.err = errors.New("proxmox down")
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: "team-a"}}); err == nil {
		t.Error("no error")
	}
	if len(rec.Events) != 2 || !strings.Contains(<-rec.Events, ReasonForeignGrantRemoved) ||
		!strings.Contains(<-rec.Events, ReasonForeignGrantNotRemoved) {
		t.Error("the removal and the failure were not both reported")
	}
}
