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
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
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

func (f *fakePlaceholders) EnsurePlaceholder(_ context.Context, nodes, storages []string, p proxmox.Placeholder) error {
	f.ensured = append(f.ensured, fmt.Sprintf("%v %v %d %s %s %s", nodes, storages, p.VMID, p.Name, p.Pool, p.Tag))
	return f.err
}

func (f *fakePlaceholders) DeletePlaceholder(_ context.Context, p proxmox.Placeholder, nodes, storages []string) ([]string, error) {
	f.deleted = append(f.deleted, fmt.Sprintf("%d %s %s %s %v %v", p.VMID, p.Name, p.Pool, p.Tag, nodes, storages))
	return nil, f.err
}

func reconcileWith(t *testing.T, cl client.Client, c *unstructured.Unstructured, ph *fakePlaceholders,
	rec *record.FakeRecorder) (ctrl.Result, error) {
	t.Helper()
	r := &ClusterControllersReconciler{Client: cl, VolumeGuardImage: "guard", Recorder: rec,
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil }}
	return r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
}

// controllerSecrets lists the configuration Secrets written for the cluster's controllers.
func controllerSecrets(t *testing.T, cl client.Client, ns string) []string {
	t.Helper()
	var list corev1.SecretList
	if err := cl.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range list.Items {
		if strings.HasPrefix(s.Name, "web-proxmox-") {
			out = append(out, s.Name)
		}
	}
	return out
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
	objs := make([]client.Object, 0, 8)
	objs = append(objs, c, tenant, env, nsObj, inst, kc)
	for _, comp := range []string{"ccm", "csi"} {
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: SecretName(comp)},
			Data: map[string][]byte{"url": []byte("https://192.0.2.10:8006"), "token": []byte("t"), "secret": []byte("s")}})
	}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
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
	want := "[pve1 pve2] [san] 7390 kurnik-x7k2p-team-a-web-volumes kurnik-x7k2p-volume_owners kurnik-x7k2p"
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
	want := "7390 kurnik-x7k2p-team-a-web-volumes kurnik-x7k2p-volume_owners kurnik-x7k2p [pve1 pve2] [san]"
	if !slices.Equal(ph.deleted, []string{want}) {
		t.Errorf("deleted %v", ph.deleted)
	}
}

// The placeholder takes the VMID before the control plane is up.
func TestPlaceholderBeforeKubeconfig(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	kc := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "web-kubeconfig"}}
	if err := cl.Delete(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	ph := &fakePlaceholders{}
	res, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10))
	if err != nil || res.RequeueAfter == 0 || len(ph.ensured) != 1 {
		t.Fatalf("res %+v, err %v, ensured %v", res, err, ph.ensured)
	}
	if got := controllerSecrets(t, cl, c.GetNamespace()); len(got) != 0 {
		t.Errorf("controllers configured before the kubeconfig: %v", got)
	}
}

// Proxmox not answering holds back a cluster's first CSI controller, but not
// new tokens for controllers that run already.
func TestPlaceholderErrorKeepsRunningControllers(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{err: errors.New("connection refused")}
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err == nil {
		t.Fatal("no error")
	}
	if got := controllerSecrets(t, cl, c.GetNamespace()); len(got) != 0 {
		t.Fatalf("first controllers configured without a placeholder: %v", got)
	}
	ph.err = nil
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	tok := &corev1.Secret{}
	if err := cl.Get(context.Background(), client.ObjectKey{Namespace: c.GetNamespace(), Name: SecretName("csi")}, tok); err != nil {
		t.Fatal(err)
	}
	tok.Data["secret"] = []byte("rotated")
	if err := cl.Update(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	ph.err = errors.New("connection refused")
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err == nil {
		t.Error("the placeholder error was dropped")
	}
	conf := &corev1.Secret{}
	if err := cl.Get(context.Background(), client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-proxmox-csi"}, conf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf.Data["config.yaml"]), "rotated") {
		t.Error("the rotated token did not reach the running CSI controller")
	}
}

// A foreign VM on the VMID: its volumes are not the cluster's, and the
// cluster is not kept for them.
func TestClusterDeletionOverForeignVM(t *testing.T) {
	cl, c := placeholderWorld(t, true)
	ph := &fakePlaceholders{err: fmt.Errorf("%w: VM 7390 is \"db\"", proxmox.ErrForeignVM)}
	rec := record.NewFakeRecorder(10)
	if _, err := reconcileWith(t, cl, c, ph, rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Events) != 1 || !strings.Contains(<-rec.Events, "VolumesNotDeleted") {
		t.Error("no event")
	}
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(gvkCluster)
	err := cl.Get(context.Background(), client.ObjectKeyFromObject(c), got)
	if err == nil && slices.Contains(got.GetFinalizers(), FinalizerVolumes) {
		t.Error("the cluster is kept")
	}
}

// A VMID that turned out not to be the cluster's own stops its running CSI
// controller.
func TestPlaceholderOrphanVolumesStopCSI(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{}
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	ph.err = fmt.Errorf("%w: VMID 7390 owns [san:vm-7390-pvc-old]", proxmox.ErrOrphanVolumes)
	rec := record.NewFakeRecorder(10)
	res, err := reconcileWith(t, cl, c, ph, rec)
	if err != nil || res.RequeueAfter != 5*time.Minute {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if len(rec.Events) != 1 || !strings.Contains(<-rec.Events, "already owns volumes") {
		t.Error("no event")
	}
	var dep appsv1.Deployment
	err = cl.Get(context.Background(), client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-proxmox-csi"}, &dep)
	if err == nil {
		t.Error("the CSI controller still runs")
	}
}
