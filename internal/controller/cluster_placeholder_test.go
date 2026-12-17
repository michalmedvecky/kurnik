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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

type fakePlaceholders struct {
	ensured []string
	deleted []string
	err     error
}

func (f *fakePlaceholders) EnsurePlaceholder(_ context.Context, node string, p proxmox.Placeholder) error {
	f.ensured = append(f.ensured, fmt.Sprintf("%s %d %s %s %s", node, p.VMID, p.Name, p.Pool, p.Tag))
	return f.err
}

func (f *fakePlaceholders) DeletePlaceholder(_ context.Context, vmid int, tag string, storages []string) ([]string, error) {
	f.deleted = append(f.deleted, fmt.Sprintf("%d %s %v", vmid, tag, storages))
	return nil, f.err
}

func placeholderWorld(t *testing.T, deleting bool) (client.Client, *unstructured.Unstructured) {
	t.Helper()
	s := vmFirewallScheme(t)
	machine := schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: gvkCluster.Version, Kind: "Machine"}
	s.AddKnownTypeWithName(machine, &unstructured.Unstructured{})
	s.AddKnownTypeWithName(machine.GroupVersion().WithKind("MachineList"), &unstructured.UnstructuredList{})
	ns := TenantNamespace("team-a")
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(ns)
	c.SetName("web")
	c.SetLabels(map[string]string{LabelTenant: "team-a"})
	c.SetAnnotations(map[string]string{AnnotationGranted: valueTrue, AnnotationControllerVMID: "7390"})
	c.SetFinalizers([]string{FinalizerVolumes})
	if deleting {
		now := metav1.NewTime(time.Now())
		c.SetDeletionTimestamp(&now)
	}
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	tenant.Spec.EnvironmentName = "lab"
	tenant.Spec.Storage = []string{"san"}
	tenant.Status.Proxmox.ControllerVMIDs = &kurnikv1.Range{Start: 7390, End: 7399}
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	env.Spec.Storage = []string{"san"}
	env.Status.Nodes = []string{"pve1", "pve2"}
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{LabelTenant: "team-a"}}}
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
		Data: map[string]string{"id": "x7k2p"}}
	kc := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-kubeconfig"}}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(c, tenant, env, nsObj, inst, kc).Build()
	return cl, c
}

func TestClusterGetsPlaceholder(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{}
	r := &ClusterControllersReconciler{Client: cl, VolumeGuardImage: "guard", Recorder: record.NewFakeRecorder(10),
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}); err != nil {
		t.Fatal(err)
	}
	want := "pve1 7390 kurnik-x7k2p-team-a-web-volumes kurnik-x7k2p-team-a kurnik-x7k2p"
	if !slices.Equal(ph.ensured, []string{want}) {
		t.Errorf("ensured %v, want %s", ph.ensured, want)
	}
}

func TestClusterPlaceholderOverForeignVM(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{err: fmt.Errorf("%w: VM 7390 is \"db\"", proxmox.ErrForeignVM)}
	rec := record.NewFakeRecorder(10)
	r := &ClusterControllersReconciler{Client: cl, VolumeGuardImage: "guard", Recorder: rec,
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil }}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
	if err != nil || res.RequeueAfter != 5*time.Minute {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if len(rec.Events) != 1 || !strings.Contains(<-rec.Events, "holds a VM kurnik did not make") {
		t.Error("no event naming the foreign VM")
	}
	var deps corev1.SecretList
	_ = cl.List(context.Background(), &deps, client.InNamespace(c.GetNamespace()))
	for _, d := range deps.Items {
		if strings.HasPrefix(d.Name, "web-proxmox-") {
			t.Errorf("controller config %s written over a foreign VM", d.Name)
		}
	}
}

func TestClusterDeletionDeletesPlaceholder(t *testing.T) {
	cl, c := placeholderWorld(t, true)
	ph := &fakePlaceholders{}
	r := &ClusterControllersReconciler{Client: cl, Recorder: record.NewFakeRecorder(10),
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil }}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ph.deleted, []string{"7390 kurnik-x7k2p [san]"}) {
		t.Errorf("deleted %v", ph.deleted)
	}
}
