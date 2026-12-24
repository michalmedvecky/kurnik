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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

const keptVolume = "san:vm-7391-pvc-kept"

// useWorld is a tenant with cluster web, whose API is a server of the test,
// and a volume of an earlier cluster.
type useWorld struct {
	t      *testing.T
	cl     client.Client
	r      *RetainedVolumeReconciler
	px     *fakeRetainedPVE
	now    time.Time
	key    client.ObjectKey
	exists []string // PersistentVolumes in the cluster, as JSON
	taken  string   // the name that another PersistentVolume there has
	status int      // what the API answers, 0 for well
	made   []corev1.PersistentVolume
}

func newUseWorld(t *testing.T) *useWorld {
	w := &useWorld{t: t, now: time.Now().Truncate(time.Second)}
	u, kubeconfig := workloadAPI(t, func(rw http.ResponseWriter, r *http.Request) {
		if w.status != 0 {
			rw.WriteHeader(w.status)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(rw, `{"items":[`+strings.Join(w.exists, ",")+`]}`)
			return
		}
		var pv corev1.PersistentVolume
		if err := json.NewDecoder(r.Body).Decode(&pv); err != nil {
			t.Error(err)
		}
		if pv.Name == w.taken {
			rw.WriteHeader(http.StatusConflict)
			return
		}
		w.made = append(w.made, pv)
		rw.WriteHeader(http.StatusCreated)
	})
	var c *unstructured.Unstructured
	w.cl, c = placeholderWorld(t, false)
	port, _ := strconv.ParseInt(u.Port(), 10, 64)
	c.Object["spec"] = map[string]any{"controlPlaneEndpoint": map[string]any{"host": u.Hostname(), "port": port}}
	tenant, kc := &kurnikv1.Tenant{}, &corev1.Secret{}
	if err := errors.Join(w.cl.Get(t.Context(), client.ObjectKey{Name: "team-a"}, tenant),
		w.cl.Get(t.Context(), client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-kubeconfig"}, kc)); err != nil {
		t.Fatal(err)
	}
	tenant.Status.Proxmox.VMIDRange = &kurnikv1.Range{Start: 7300, End: 7399}
	kc.Data = kubeconfig.Data
	v := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "vm-7391-pvc-kept", Generation: 1,
		Finalizers: []string{FinalizerRetainedVolume}},
		Status: kurnikv1.RetainedVolumeStatus{FromClusterName: "old", VolumeID: keptVolume, ClaimNamespace: "shop", ClaimName: "data-db-0",
			PersistentVolume: &kurnikv1.RetainedPersistentVolume{Name: "pvc-kept", StorageClassName: "fast", FSType: "xfs",
				Attributes: map[string]string{"cache": "none", "replicate": "true"}}}}
	if err := errors.Join(w.cl.Update(t.Context(), c), w.cl.Status().Update(t.Context(), tenant), w.cl.Update(t.Context(), kc),
		w.cl.Create(t.Context(), v)); err != nil {
		t.Fatal(err)
	}
	w.key = client.ObjectKeyFromObject(v)
	w.px = &fakeRetainedPVE{have: []proxmox.OwnedVolume{{VolID: keptVolume, Size: 3 * gib}}, fakeVolumes: fakeVolumes{
		vms:     []map[string]any{{"vmid": 7301, "node": "pve1", "type": "qemu"}},
		configs: map[string]map[string]any{}}}
	w.r = &RetainedVolumeReconciler{Client: w.cl, Volumes: NewRetainedVolumes(w.cl), Now: func() time.Time { return w.now },
		Proxmox: func(context.Context, *kurnikv1.ProxmoxEnvironment) (RetainedVolumeAPI, error) { return w.px, nil }}
	return w
}

// want sets spec.clusterName, as an owner does.
func (w *useWorld) want(cluster string) {
	w.t.Helper()
	v := w.volume()
	v.Spec.ClusterName = cluster
	v.Generation++
	if err := w.cl.Update(w.t.Context(), v); err != nil {
		w.t.Fatal(err)
	}
}

func (w *useWorld) volume() *kurnikv1.RetainedVolume {
	w.t.Helper()
	v := &kurnikv1.RetainedVolume{}
	if err := w.cl.Get(w.t.Context(), w.key, v); err != nil {
		w.t.Fatal(err)
	}
	return v
}

func (w *useWorld) cluster() *unstructured.Unstructured {
	w.t.Helper()
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := w.cl.Get(w.t.Context(), client.ObjectKey{Namespace: w.key.Namespace, Name: "web"}, c); err != nil {
		w.t.Fatal(err)
	}
	return c
}

// expect reconciles, and wants the volume in the cluster of this UID, with the
// condition's reason.
func (w *useWorld) expect(uid, reason string) {
	w.t.Helper()
	if _, err := w.r.Reconcile(w.t.Context(), ctrl.Request{NamespacedName: w.key}); err != nil {
		w.t.Fatal(err)
	}
	v := w.volume()
	c := meta.FindStatusCondition(v.Status.Conditions, "Ready")
	if string(v.Status.ClusterUID) != uid || c == nil || c.Reason != reason {
		w.t.Fatalf("cluster %q, condition %+v, want %q %s", v.Status.ClusterUID, c, uid, reason)
	}
}

// attached lets the VM have the volume, or not.
func (w *useWorld) attached(yes bool) {
	conf := map[string]any{}
	if yes {
		conf["scsi1"] = keptVolume + ",size=3G"
	}
	w.px.configs["/nodes/pve1/qemu/7301/config"] = conf
}

// request is the guard's request to delete the volume.
func (w *useWorld) request(uid string) *corev1.ConfigMap {
	w.t.Helper()
	id := "lab//" + strings.Replace(keptVolume, ":", "/", 1)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: w.key.Namespace, Name: volumeguard.DeletionName(id),
		Labels: map[string]string{volumeguard.LabelVolumeDelete: "web"}},
		Data: map[string]string{volumeguard.KeyVolumeID: id, volumeguard.KeyClusterUID: uid}}
	if err := w.cl.Create(w.t.Context(), cm); err != nil {
		w.t.Fatal(err)
	}
	return cm
}

func inCluster(name, policy, more string) string {
	return fmt.Sprintf(`{"metadata":{"name":%q%s},"spec":{"persistentVolumeReclaimPolicy":%q,"csi":{"driver":%q,"volumeHandle":"lab//%s"}}}`,
		name, more, policy, csiDriver, strings.Replace(keptVolume, ":", "/", 1))
}

func TestRetainedVolumeGoesToCluster(t *testing.T) {
	w := newUseWorld(t)
	w.expect("", "Retained")
	w.want("web")
	w.expect("uid-web", "InCluster")
	if len(w.made) != 1 {
		t.Fatalf("%d PersistentVolumes", len(w.made))
	}
	pv := w.made[0]
	if size := pv.Spec.Capacity[corev1.ResourceStorage]; pv.Name != "pvc-kept" || pv.Annotations[annotationProvisionedBy] != csiDriver ||
		size.String() != "3Gi" || pv.Spec.PersistentVolumeReclaimPolicy != "Retain" || pv.Spec.StorageClassName != "fast" ||
		pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.Namespace != "shop" || pv.Spec.ClaimRef.Name != "data-db-0" || len(pv.Spec.AccessModes) != 1 {
		t.Errorf("made %+v", pv)
	}
	if s := pv.Spec.CSI; s.VolumeHandle != "lab//san/vm-7391-pvc-kept" || s.FSType != "xfs" || len(s.VolumeAttributes) != 1 || s.VolumeAttributes["cache"] != "none" {
		t.Errorf("made %+v", s)
	}
	w.expect("uid-web", "InCluster")
	if len(w.made) != 1 {
		t.Error("made it again")
	}

	// It leaves only after the last call that a guard let through, and once no
	// VM has it.
	w.attached(true)
	cm := w.request("uid-web")
	w.want("")
	w.expect("uid-web", "Releasing")
	if w.volume().Status.ReleasingSince == nil {
		t.Fatal("the guard still lets it be attached")
	}
	if err := w.cl.Get(t.Context(), client.ObjectKeyFromObject(cm), cm); !apierrors.IsNotFound(err) {
		t.Errorf("the request to delete it stays: %v", err)
	}
	w.now = w.now.Add(releaseWait - time.Second)
	w.attached(false)
	w.expect("uid-web", "Releasing")
	w.attached(true)
	w.now = w.now.Add(2 * time.Second)
	w.expect("uid-web", "InUse")
	w.attached(false)
	w.expect("", "Released")
	w.expect("", "Retained")

	// And back, where its PersistentVolume is still there.
	w.want("web")
	w.exists = []string{inCluster("pvc-kept", "Retain", "")}
	w.expect("uid-web", "InCluster")
	if len(w.made) != 1 {
		t.Error("made a second one")
	}
}

func TestRetainedVolumeWaitsForCluster(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(w *useWorld)
		want   string
		reason string
		after  func(w *useWorld) // removes the cause
	}{
		"no such cluster": {want: "nowhere", reason: "NoCluster"},
		"not granted": {reason: "ClusterNotGranted", before: func(w *useWorld) {
			c := w.cluster()
			c.SetAnnotations(nil)
			_ = w.cl.Update(w.t.Context(), c)
		}},
		"being deleted": {reason: "ClusterDeleted", before: func(w *useWorld) { _ = w.cl.Delete(w.t.Context(), w.cluster()) }},
		"a VM has it": {reason: "InUse", before: func(w *useWorld) { w.attached(true) },
			after: func(w *useWorld) { w.attached(false) }},
		"no answer": {reason: "ClusterNotReady", before: func(w *useWorld) { w.status = 503 },
			after: func(w *useWorld) { w.status = 0 }},
		"one with Delete is there": {reason: "VolumeInTheWay",
			before: func(w *useWorld) {
				w.exists = []string{inCluster("a", "Retain", ""), inCluster("b", "Delete", "")}
			},
			after: func(w *useWorld) { w.exists = w.exists[:1] }},
		"one is being deleted": {reason: "VolumeInTheWay",
			before: func(w *useWorld) {
				w.exists = []string{inCluster("a", "Retain", `,"deletionTimestamp":"2026-01-01T00:00:00Z"`)}
			},
			after: func(w *useWorld) { w.exists = nil }},
		"storage taken from the tenant": {reason: "StorageNotAllowed", before: func(w *useWorld) {
			t := &kurnikv1.Tenant{}
			_ = w.cl.Get(w.t.Context(), client.ObjectKey{Name: "team-a"}, t)
			t.Spec.Storage = []string{"nfs"}
			_ = w.cl.Update(w.t.Context(), t)
		}},
		"gone from Proxmox": {reason: "MissingOnProxmox", before: func(w *useWorld) { w.px.have = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newUseWorld(t)
			if tc.before != nil {
				tc.before(w)
			}
			if tc.want == "" {
				tc.want = "web"
			}
			w.want(tc.want)
			w.expect("", tc.reason)
			if len(w.made) != 0 {
				t.Errorf("made %+v", w.made)
			}
			if tc.after != nil {
				tc.after(w)
				w.expect("uid-web", "InCluster")
			}
		})
	}
}

func TestRetainedVolumeNameTaken(t *testing.T) {
	w := newUseWorld(t)
	w.taken = "pvc-kept"
	w.want("web")
	w.expect("uid-web", "InCluster")
	if len(w.made) != 1 || w.made[0].Name != "vm-7391-pvc-kept" {
		t.Errorf("made %+v", w.made)
	}
}

// The cluster that has the volume is deleted: what it says decides, and a later
// cluster of its name does not get the volume by itself.
func TestClusterWithRetainedVolumeDeleted(t *testing.T) {
	for _, policy := range []string{"Retain", "Delete"} {
		t.Run(policy, func(t *testing.T) {
			w := newUseWorld(t)
			w.want("web")
			w.expect("uid-web", "InCluster")
			w.exists = []string{inCluster("db", policy, "")}
			if err := w.cl.Delete(t.Context(), w.cluster()); err != nil {
				t.Fatal(err)
			}
			w.expect("uid-web", "Releasing")
			w.now = w.now.Add(2 * releaseWait)
			w.expect("uid-web", "Releasing") // the cluster has yet to say

			c := w.cluster()
			_ = unstructured.SetNestedField(c.Object, true, "status", "initialization", "controlPlaneInitialized")
			if err := w.cl.Update(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			policies := &VolumePolicyReconciler{Client: w.cl, Volumes: w.r.Volumes, Recorder: record.NewFakeRecorder(10)}
			if _, err := policies.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}); err != nil {
				t.Fatal(err)
			}
			if _, err := reconcileWith(t, w.cl, c, &fakePlaceholders{}, record.NewFakeRecorder(10)); err != nil {
				t.Fatal(err)
			}
			if policy == "Delete" {
				if _, err := w.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: w.key}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: w.key}); err != nil {
					t.Fatal(err)
				}
				if err := w.cl.Get(t.Context(), w.key, &kurnikv1.RetainedVolume{}); !apierrors.IsNotFound(err) || len(w.px.fakeVolumes.deleted) != 1 {
					t.Errorf("object: %v, deleted %v", err, w.px.fakeVolumes.deleted)
				}
				return
			}
			if v := w.volume(); v.Status.PersistentVolume.Name != "db" || v.Status.ClaimName != "" {
				t.Errorf("does not remember what the cluster said last: %+v", v.Status)
			}
			w.expect("", "Released")
			w.expect("", "NoCluster")
			later := c.DeepCopy()
			later.SetUID("uid-later")
			later.SetResourceVersion("")
			later.SetDeletionTimestamp(nil)
			if err := w.cl.Create(t.Context(), later); err != nil {
				t.Fatal(err)
			}
			w.expect("", "NewCluster")
			w.want("")
			w.want("web")
			w.expect("uid-later", "InCluster")
		})
	}
}

// Owners may write the object, but not leave the disk behind that way.
func TestRetainedVolumeKeepsFinalizer(t *testing.T) {
	w := newUseWorld(t)
	v := w.volume()
	v.Finalizers = nil
	if err := w.cl.Update(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	w.expect("", "Retained")
	if len(w.volume().Finalizers) != 1 {
		t.Error("no finalizer")
	}
}

// A request to delete a volume that another cluster made counts only for the
// cluster that has it, and if that one says Delete at that moment.
func TestDeletionOfTakenVolume(t *testing.T) {
	for name, tc := range map[string]struct {
		uid     string
		policy  string
		leaving bool
		status  int
		deleted bool
		retried bool
	}{
		"says Delete":            {uid: "uid-web", policy: "Delete", deleted: true},
		"says Retain by now":     {uid: "uid-web", policy: "Retain"},
		"no volume names it":     {uid: "uid-web"},
		"of an earlier cluster":  {uid: "uid-before", policy: "Delete"},
		"does not say who asked": {policy: "Delete"},
		"is leaving":             {uid: "uid-web", policy: "Delete", leaving: true},
		"does not answer":        {uid: "uid-web", policy: "Delete", status: 503, retried: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newUseWorld(t)
			w.want("web")
			w.expect("uid-web", "InCluster")
			if tc.leaving {
				w.want("")
				w.expect("uid-web", "Releasing")
			}
			if tc.policy != "" {
				w.exists = []string{inCluster("db", tc.policy, "")}
			}
			w.status = tc.status
			cm := w.request(tc.uid)
			r := &VolumeDeletionReconciler{Client: w.cl, Live: w.cl, Recorder: record.NewFakeRecorder(10), Volumes: w.r.Volumes,
				Proxmox: func(context.Context, *kurnikv1.ProxmoxEnvironment) (VolumeAPI, error) { return w.px, nil }}
			_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
			if (err != nil) != tc.retried || (len(w.px.fakeVolumes.deleted) == 1) != tc.deleted {
				t.Fatalf("%v, deleted %v", err, w.px.fakeVolumes.deleted)
			}
			// Done or void, it does not stand in the way of a later one.
			if err := w.cl.Get(t.Context(), client.ObjectKeyFromObject(cm), cm); apierrors.IsNotFound(err) == tc.retried {
				t.Errorf("the request: %v", err)
			}
			if v := w.volume(); v.DeletionTimestamp.IsZero() == tc.deleted {
				t.Errorf("the object is deleted: %v", v.DeletionTimestamp)
			}
		})
	}
}

// The webhook names a volume that the cluster took over, too.
func TestTakenVolumeIsNamed(t *testing.T) {
	w := newUseWorld(t)
	w.want("web")
	w.expect("uid-web", "InCluster")
	w.exists = []string{inCluster("db", "Retain", "")}
	c := w.cluster()
	_ = unstructured.SetNestedField(c.Object, true, "status", "initialization", "controlPlaneInitialized")
	if got, err := w.r.Volumes.Of(t.Context(), c); err != nil || got != "vm-7391-pvc-kept" {
		t.Errorf("%q, %v", got, err)
	}
	c.SetUID("uid-other")
	if got, err := w.r.Volumes.Of(t.Context(), c); err != nil || got != "" {
		t.Errorf("%q, %v", got, err)
	}
}
