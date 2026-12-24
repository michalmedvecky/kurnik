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
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestVolumePolicies(t *testing.T) {
	pv := func(name, policy, handle, more string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"persistentVolumeReclaimPolicy":%q,%s"csi":{"driver":%q,"volumeHandle":%q,`+
			`"fsType":"xfs","volumeAttributes":{"cache":"none"},"nodeStageSecretRef":{"name":"luks","namespace":"shop"}}}}`,
			name, policy, more, csiDriver, handle)
	}
	full := `"claimRef":{"namespace":"shop","name":"data-db-0"},"storageClassName":"san","accessModes":["ReadWriteOnce"],` +
		`"volumeMode":"Filesystem","mountOptions":["noatime"],`
	details := func(name string) *VolumeDetails {
		return &VolumeDetails{Name: name, FSType: "xfs", Attributes: map[string]string{"cache": "none"},
			NodeStageSecret: &corev1.SecretReference{Name: "luks", Namespace: "shop"}}
	}
	db := details("db")
	db.ClaimNamespace, db.ClaimName, db.StorageClassName = "shop", "data-db-0", "san"
	db.AccessModes, db.VolumeMode = []corev1.PersistentVolumeAccessMode{"ReadWriteOnce"}, ptr.To(corev1.PersistentVolumeFilesystem)
	db.MountOptions = []string{"noatime"}

	start := time.Now().Truncate(time.Second)
	for name, tc := range map[string]struct {
		volumes  []string
		status   int
		busy     bool
		moved    bool
		neverUp  bool
		machines bool
		secret   string // of the kubeconfig: "gone", "never seen", or "of an earlier cluster"
		waited   time.Duration
		want     *VolumePolicies // nil: asked again later
	}{
		"what stays and what goes": {
			volumes: []string{
				pv("db", "Retain", "lab//san/vm-7390-pvc-db", full),
				pv("cache", "Delete", "lab/pve1/fast/7390/vm-7390-pvc-cache.raw", full),
				// Two for one disk, in both orders: it goes only if both say so.
				pv("a1", "Delete", "lab//san/vm-7390-pvc-a", ""), pv("a2", "Retain", "lab//san/vm-7390-pvc-a", ""),
				pv("b1", "Retain", "lab//san/vm-7390-pvc-b", ""), pv("b2", "Delete", "lab//san/vm-7390-pvc-b", ""),
				pv("c1", "Delete", "lab//san/vm-7390-pvc-c", ""), pv("c2", "Delete", "x/y/san/vm-7390-pvc-c", ""),
				pv("d", "Recycle", "lab//san/vm-7390-pvc-d", ""),
				// Too large to keep, but the disk stays.
				pv("e", "Retain", "lab//san/vm-7390-pvc-e", `"storageClassName":"`+strings.Repeat("x", maxPolicyDetails)+`",`),
				// Other clusters', and no disk at all.
				pv("f", "Delete", "lab//san/vm-7391-pvc-f", ""), pv("g", "Delete", "lab//san/vm-73901-pvc-g", ""),
				pv("h", "Delete", "nothing", ""), `{"spec":{"nfs":{"path":"/"}}}`,
			},
			want: &VolumePolicies{Answered: true, Disks: map[string]DiskPolicy{
				"san:vm-7390-pvc-db":              {Volume: db},
				"fast:7390/vm-7390-pvc-cache.raw": {Delete: true},
				"san:vm-7390-pvc-a":               {Volume: details("a2")},
				"san:vm-7390-pvc-b":               {Volume: details("b1")},
				"san:vm-7390-pvc-c":               {Delete: true},
				"san:vm-7390-pvc-d":               {Volume: details("d")},
				"san:vm-7390-pvc-e":               {},
			}},
		},
		"no volumes": {want: &VolumePolicies{Answered: true}},
		"too large for a Secret": {
			volumes: func() (v []string) {
				for i := range 60 {
					v = append(v, pv("p", "Delete", fmt.Sprintf("r//%s/vm-7390-p%d", strings.Repeat("<", 4000), i), ""))
				}
				return v
			}(),
			want: &VolumePolicies{Why: tooMany},
		},
		"never had an API":             {neverUp: true, want: &VolumePolicies{Why: "the cluster never had an API"}},
		"answered another deletion":    {moved: true, want: &VolumePolicies{Answered: true}},
		"never its turn":               {busy: true, waited: 11 * time.Minute, want: &VolumePolicies{}},
		"not its turn":                 {busy: true, waited: 6 * time.Minute},
		"kubeconfig deleted first":     {secret: "gone", want: &VolumePolicies{Answered: true}},
		"an earlier cluster's":         {secret: "of an earlier cluster", waited: 2 * time.Minute, want: &VolumePolicies{}},
		"kubeconfig never seen":        {secret: "never seen", waited: 2 * time.Minute, want: &VolumePolicies{}},
		"no answer yet":                {status: 503},
		"no answer, machines are left": {status: 503, machines: true, waited: 4 * time.Minute},
		"no answer, no machine":        {status: 503, waited: 2 * time.Minute, want: &VolumePolicies{}},
		"no answer in time":            {status: 503, machines: true, waited: 6 * time.Minute, want: &VolumePolicies{}},
	} {
		t.Run(name, func(t *testing.T) {
			u, kubeconfig := workloadAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(max(tc.status, http.StatusOK))
				_, _ = io.WriteString(w, `{"items":[`+strings.Join(tc.volumes, ",")+`]}`)
			})
			port, _ := strconv.ParseInt(u.Port(), 10, 64)
			c := &unstructured.Unstructured{Object: map[string]any{
				"spec":   map[string]any{"controlPlaneEndpoint": map[string]any{"host": u.Hostname(), "port": port}},
				"status": map[string]any{"initialization": map[string]any{"controlPlaneInitialized": !tc.neverUp}}}}
			c.SetGroupVersionKind(gvkCluster)
			c.SetNamespace("tenant-a")
			c.SetName("web")
			c.SetUID("uid-web")
			c.SetAnnotations(map[string]string{AnnotationControllerVMID: "7390"})
			c.SetFinalizers([]string{FinalizerVolumes})
			c.SetDeletionTimestamp(&metav1.Time{Time: start})
			// Left by an earlier cluster of the same name, or an earlier deletion.
			before := c.DeepCopy()
			if tc.moved {
				before.SetDeletionTimestamp(&metav1.Time{Time: start.Add(-time.Hour)})
			} else {
				before.SetUID("uid-before")
			}
			old := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: volumePoliciesName("web")},
				Data: map[string][]byte{keyPolicies: policiesOf(t, before)}}
			s := vmFirewallScheme(t)
			gv := gvkCluster.GroupVersion()
			s.AddKnownTypeWithName(gv.WithKind("Machine"), &unstructured.Unstructured{})
			s.AddKnownTypeWithName(gv.WithKind("MachineList"), &unstructured.UnstructuredList{})
			objs := []client.Object{c, kubeconfig, old}
			if tc.machines {
				m := &unstructured.Unstructured{}
				m.SetGroupVersionKind(gv.WithKind("Machine"))
				m.SetNamespace("tenant-a")
				m.SetName("web-1")
				m.SetLabels(map[string]string{LabelClusterName: "web"})
				objs = append(objs, m)
			}
			cl := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
			rec := record.NewFakeRecorder(10)
			r := &VolumePolicyReconciler{Client: cl, Volumes: NewRetainedVolumes(cl), Recorder: rec,
				Now: func() time.Time { return start.Add(tc.waited) }}
			if tc.secret != "" {
				if err := cl.Delete(t.Context(), kubeconfig); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.secret {
			case "gone":
				r.Volumes.keepKubeconfig(c, kubeconfig.Data["value"])
			case "of an earlier cluster":
				earlier := c.DeepCopy()
				earlier.SetUID("uid-before")
				r.Volumes.keepKubeconfig(earlier, kubeconfig.Data["value"])
			}
			if tc.busy {
				r.Volumes.tenants["tenant-a"] = true
			}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}
			res, err := r.Reconcile(t.Context(), req)
			if tc.want == nil {
				if err != nil || res.RequeueAfter == 0 {
					t.Fatalf("not asked again: %+v, %v", res, err)
				}
				if p, err := readVolumePolicies(t.Context(), cl, c); p != nil || err != nil {
					t.Errorf("stored without an answer: %+v, %v", p, err)
				}
				return
			}
			if err == nil {
				t.Fatal("the earlier cluster's policies were not in the way")
			}
			if _, err := r.Reconcile(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			got, err := readVolumePolicies(t.Context(), cl, c)
			if err != nil || got == nil {
				t.Fatalf("%+v, %v", got, err)
			}
			if !tc.want.Answered && got.Why == "" {
				t.Error("no reason")
			}
			if tc.want.Why == "" {
				got.Why = ""
			}
			if !got.Asked.Time.Equal(start) {
				t.Errorf("asked %s, want %s", got.Asked, start)
			}
			got.Asked, got.ClusterUID = metav1.Time{}, ""
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
			if events := drain(rec); len(events) != 1 {
				t.Errorf("events %q", events)
			}
		})
	}
}
