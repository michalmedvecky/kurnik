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

package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// testPause is the webhook over a tenant "a" with a large quota.
func testPause(t *testing.T) ClusterPause {
	t.Helper()
	return quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}, nil)
}

func quotaPause(t *testing.T, quota kurnikv1.Quota, conds []metav1.Condition, objs ...client.Object) ClusterPause {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := kurnikv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tenant-a", Labels: map[string]string{"kurnik.run/tenant": "a"}}}
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"},
		Spec: kurnikv1.TenantSpec{Quota: kurnikv1.TenantQuota{Quota: quota}}, Status: kurnikv1.TenantStatus{Conditions: conds}}
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kurnik-system", Name: "kurnik-installation"},
		Data: map[string]string{"id": "abcde", "oidcIssuerURL": "https://platform.example", "oidcClientID": "all",
			"oidcMaxTokenLifetimeMinutes": "60"}}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(append([]client.Object{ns, tenant, inst}, objs...)...).Build()
	return ClusterPause{Reader: cl}
}

// sized is a cluster with one control plane and one pool of n workers, at
// the class defaults (2 and 4 vCPUs), granted with the given reservation.
func sized(name string, workers int64, reserved string) map[string]any {
	ann := map[string]string{}
	if reserved != "" {
		ann["kurnik.run/granted"] = "true"
		ann["kurnik.run/reserved"] = reserved
	}
	c := cluster(ann, false)
	c["metadata"].(map[string]any)["name"] = name
	topo := c["spec"].(map[string]any)["topology"].(map[string]any)
	topo["controlPlane"] = map[string]any{"replicas": int64(1)}
	topo["workers"] = map[string]any{"machineDeployments": []any{
		map[string]any{"name": "pool-1", "class": "worker", "replicas": workers},
	}}
	return c
}

// Worst case of sized(n): control plane 2x(2/4/40), pool (n+1)x(4/8/60).
func reservation(workers int) string {
	b, _ := json.Marshal(kurnikv1.Quota{VCPUs: 4 + 4*(workers+1), MemoryGiB: 8 + 8*(workers+1),
		DiskGiB: 80 + 60*(workers+1), Clusters: 1})
	return string(b)
}

func handle(t *testing.T, p ClusterPause, op admissionv1.Operation, oldObj, newObj map[string]any) admission.Response {
	t.Helper()
	req := admissionv1.AdmissionRequest{Operation: op, Namespace: "tenant-a"}
	if oldObj != nil {
		b, _ := json.Marshal(oldObj)
		req.OldObject = runtime.RawExtension{Raw: b}
	}
	b, _ := json.Marshal(newObj)
	req.Object = runtime.RawExtension{Raw: b}
	return p.Handle(context.Background(), admission.Request{AdmissionRequest: req})
}

func reservedPatch(r admission.Response) string {
	for _, p := range r.Patches {
		if strings.HasSuffix(p.Path, "kurnik.run~1reserved") {
			s, _ := p.Value.(string)
			return s
		}
	}
	return ""
}

func TestGrowthWithinQuotaRaisesReservation(t *testing.T) {
	// 2 workers reserve 16 vCPUs; 4 workers reserve 24. Quota 30.
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 30, MemoryGiB: 100, DiskGiB: 1000, Clusters: 2}, nil)
	r := handle(t, p, admissionv1.Update, sized("web", 2, reservation(2)), sized("web", 4, reservation(2)))
	if !r.Allowed {
		t.Fatalf("refused: %v", r.Result)
	}
	var got kurnikv1.Quota
	if err := json.Unmarshal([]byte(reservedPatch(r)), &got); err != nil || got.VCPUs != 24 {
		t.Fatalf("reservation patch = %q, want 24 vCPUs", reservedPatch(r))
	}
}

func TestLargerMaxSurgeIsGrowth(t *testing.T) {
	surging := sized("web", 2, reservation(2))
	mds := surging["spec"].(map[string]any)["topology"].(map[string]any)["workers"].(map[string]any)["machineDeployments"].([]any)
	mds[0].(map[string]any)["rollout"] = map[string]any{"strategy": map[string]any{
		"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "150%"}}} // 3 machines instead of 1
	big := kurnikv1.Quota{VCPUs: 24, MemoryGiB: 100, DiskGiB: 1000, Clusters: 1}
	r := handle(t, quotaPause(t, big, nil), admissionv1.Update, sized("web", 2, reservation(2)), surging)
	if !r.Allowed || !strings.Contains(reservedPatch(r), `"vcpus":24`) {
		t.Fatalf("fits: allowed %v, %v, reservation %q", r.Allowed, r.Result, reservedPatch(r))
	}
	small := big
	small.VCPUs = 23
	r = handle(t, quotaPause(t, small, nil), admissionv1.Update, sized("web", 2, reservation(2)), surging)
	if r.Allowed || !strings.Contains(r.Result.Message, "maxSurge") {
		t.Fatalf("over the quota: allowed %v, %v", r.Allowed, r.Result)
	}
}

func TestGrowthOverQuotaIsRefused(t *testing.T) {
	// Another cluster reserves 16; web grows from 16 to 24; quota 30.
	other := &unstructured.Unstructured{Object: sized("api", 2, reservation(2))}
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 30, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 2}, nil, other)
	r := handle(t, p, admissionv1.Update, sized("web", 2, reservation(2)), sized("web", 4, reservation(2)))
	if r.Allowed {
		t.Fatal("growth past the quota was allowed")
	}
	msg := r.Result.Message
	for _, want := range []string{"[OverQuota]", `Cluster "web" cannot grow`, "24 vCPUs", "at most 14 vCPUs (quota 30, other clusters 16)", "raise the tenant's quota"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "api") {
		t.Errorf("message %q names another cluster", msg)
	}
}

func TestShrinkAndOtherChangesPass(t *testing.T) {
	// Quota below even the current reservation: only growth is refused.
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 1, MemoryGiB: 1, DiskGiB: 1, Clusters: 0}, nil)
	r := handle(t, p, admissionv1.Update, sized("web", 4, reservation(4)), sized("web", 2, reservation(4)))
	if !r.Allowed || reservedPatch(r) != "" {
		t.Fatalf("shrink: allowed %v, patch %q (%v)", r.Allowed, reservedPatch(r), r.Result)
	}
	r = handle(t, p, admissionv1.Update, sized("web", 4, reservation(4)), sized("web", 4, reservation(4)))
	if !r.Allowed {
		t.Fatalf("unchanged size refused: %v", r.Result)
	}
	// Not granted yet: the grant decides, not admission.
	r = handle(t, p, admissionv1.Update, sized("web", 2, ""), sized("web", 40, ""))
	if !r.Allowed {
		t.Fatalf("waiting cluster refused: %v", r.Result)
	}
}

func TestNoGrowthWhileTenantIsOverQuota(t *testing.T) {
	over := []metav1.Condition{{Type: "WithinQuota", Status: metav1.ConditionFalse, Reason: "OverQuota", LastTransitionTime: metav1.Now()}}
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}, over)
	r := handle(t, p, admissionv1.Update, sized("web", 2, reservation(2)), sized("web", 3, reservation(2)))
	if r.Allowed || !strings.HasPrefix(r.Result.Message, "[OverQuota]") {
		t.Fatalf("growth while over the quota: allowed %v, %q", r.Allowed, r.Result.Message)
	}
	r = handle(t, p, admissionv1.Update, sized("web", 2, reservation(2)), sized("web", 1, reservation(2)))
	if !r.Allowed {
		t.Fatalf("shrink while over the quota refused: %v", r.Result)
	}
}

func TestCreateWarnings(t *testing.T) {
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 20, MemoryGiB: 100, DiskGiB: 1000, Clusters: 2}, nil)
	r := handle(t, p, admissionv1.Create, nil, sized("web", 2, ""))
	if !r.Allowed || len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], "[Reservation]") ||
		!strings.Contains(r.Warnings[0], "16 vCPUs") || !strings.Contains(r.Warnings[0], "20 vCPUs") {
		t.Fatalf("fits: allowed %v, warnings %q", r.Allowed, r.Warnings)
	}
	r = handle(t, p, admissionv1.Create, nil, sized("big", 10, ""))
	if !r.Allowed {
		t.Fatalf("an over-quota create is admitted and waits, but was refused: %v", r.Result)
	}
	if len(r.Warnings) != 2 || !strings.HasPrefix(r.Warnings[1], "[OverQuota]") || !strings.Contains(r.Warnings[1], "will wait") {
		t.Fatalf("does not fit: warnings %q", r.Warnings)
	}
}

func TestQuotaFailsClosedWithoutReader(t *testing.T) {
	r := handle(t, ClusterPause{}, admissionv1.Update, sized("web", 2, reservation(2)), sized("web", 4, reservation(2)))
	if r.Allowed {
		t.Fatal("growth allowed without a way to check the quota")
	}
}

func TestCreateRefusesPlatformAnnotations(t *testing.T) {
	c := sized("web", 1, "")
	c["metadata"].(map[string]any)["annotations"] = map[string]any{"kurnik.run/refused": "OverQuota: forged"}
	if r := handle(t, testPause(t), admissionv1.Create, nil, c); r.Allowed {
		t.Fatal("a cluster created with kurnik.run/refused was allowed")
	}
}

func TestGrowthWithoutTenantIsRefused(t *testing.T) {
	p := testPause(t)
	r := p.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Update, Namespace: "tenant-gone",
		OldObject: runtime.RawExtension{Raw: mustJSON(t, sized("web", 2, reservation(2)))},
		Object:    runtime.RawExtension{Raw: mustJSON(t, sized("web", 4, reservation(2)))},
	}})
	if r.Allowed {
		t.Fatal("growth of a cluster without a tenant was allowed")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pools is sized("web") granted with the reservation, with these pools:
// name, replicas, vCPUs of a machine.
func pools(reserved kurnikv1.Quota, ps ...[3]any) map[string]any {
	b, _ := json.Marshal(reserved)
	c := sized("web", 1, string(b))
	mds := make([]any, 0, len(ps))
	for _, p := range ps {
		mds = append(mds, map[string]any{"name": p[0], "class": "worker", "replicas": p[1],
			"variables": map[string]any{"overrides": []any{map[string]any{"name": "workerSize",
				"value": map[string]any{"vcpus": p[2], "memoryGiB": 8, "diskGiB": 60}}}}})
	}
	c["spec"].(map[string]any)["topology"].(map[string]any)["workers"] = map[string]any{"machineDeployments": mds}
	return c
}

func TestReservationCoversOldAndNewMachines(t *testing.T) {
	// The control plane reserves 4 vCPUs; a pool of n machines n+1 times its size.
	cases := []struct {
		name     string
		reserved int
		old, new [][3]any
		want     int // vCPUs reserved after the update
	}{
		{"a swapped pool", 24, [][3]any{{"a", 4, 4}}, [][3]any{{"b", 4, 4}}, 44},
		{"a pool added while a removed one is still reserved", 24, nil, [][3]any{{"b", 4, 4}}, 44},
		{"a removed pool", 24, [][3]any{{"a", 4, 4}}, nil, 24},
		{"fewer machines", 24, [][3]any{{"a", 4, 4}}, [][3]any{{"a", 2, 4}}, 24},
		{"more machines", 24, [][3]any{{"a", 4, 4}}, [][3]any{{"a", 6, 4}}, 32},
		{"larger machines", 24, [][3]any{{"a", 4, 4}}, [][3]any{{"a", 4, 8}}, 44},
		{"smaller machines", 44, [][3]any{{"a", 4, 8}}, [][3]any{{"a", 4, 4}}, 44},
		// Two of 64, or one of 64 beside 31 of 4, but never 32 of 64.
		{"many small machines for one large", 132, [][3]any{{"a", 1, 64}}, [][3]any{{"a", 31, 4}}, 260},
		{"one pool smaller, another larger", 44, [][3]any{{"a", 4, 4}, {"b", 4, 4}}, [][3]any{{"a", 0, 4}, {"b", 8, 4}}, 60},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := kurnikv1.Quota{VCPUs: c.reserved, MemoryGiB: 500, DiskGiB: 5000, Clusters: 1}
			quota := kurnikv1.Quota{VCPUs: c.want, MemoryGiB: 100000, DiskGiB: 100000, Clusters: 1}
			r := handle(t, quotaPause(t, quota, nil), admissionv1.Update, pools(res, c.old...), pools(res, c.new...))
			got := res
			if p := reservedPatch(r); p != "" {
				if err := json.Unmarshal([]byte(p), &got); err != nil {
					t.Fatal(err)
				}
			}
			if !r.Allowed || got.VCPUs != c.want {
				t.Fatalf("allowed %v (%v), reserved %d vCPUs, want %d", r.Allowed, r.Result, got.VCPUs, c.want)
			}
			if c.want == c.reserved {
				return
			}
			quota.VCPUs--
			if r = handle(t, quotaPause(t, quota, nil), admissionv1.Update, pools(res, c.old...), pools(res, c.new...)); r.Allowed {
				t.Fatal("allowed with a quota one vCPU too small")
			}
		})
	}
}

// topologySeen is the status of a cluster whose generation the topology
// controller has handled.
func topologySeen(generation int64) map[string]any {
	return map[string]any{"conditions": []any{map[string]any{
		"type": "TopologyReconciled", "status": "False", "observedGeneration": generation}}}
}

func TestPoolWithoutReplicasCountsItsMachines(t *testing.T) {
	const autoscaler = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-"
	res := kurnikv1.Quota{VCPUs: 48, MemoryGiB: 5000, DiskGiB: 5000, Clusters: 1}
	// One pool of 4 or 64 vCPUs; replicas nil leaves them unset with the
	// autoscaler between 1 and 1.
	web := func(replicas any, vcpus int, seen bool) map[string]any {
		c := pools(res, [3]any{"a", replicas, vcpus})
		c["metadata"].(map[string]any)["generation"] = int64(7)
		c["status"] = topologySeen(6)
		if seen {
			c["status"] = topologySeen(7)
		}
		if replicas == nil {
			topo := c["spec"].(map[string]any)["topology"].(map[string]any)
			md := topo["workers"].(map[string]any)["machineDeployments"].([]any)[0].(map[string]any)
			delete(md, "replicas")
			md["metadata"] = map[string]any{"annotations": map[string]any{
				autoscaler + "min-size": "1", autoscaler + "max-size": "1"}}
		}
		return c
	}
	upTo10 := web(nil, 4, true)
	pool := upTo10["spec"].(map[string]any)["topology"].(map[string]any)["workers"].(map[string]any)["machineDeployments"].([]any)[0]
	pool.(map[string]any)["metadata"].(map[string]any)["annotations"].(map[string]any)[autoscaler+"max-size"] = "10"
	md := func(replicas int64) client.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"replicas": replicas}}}
		u.SetAPIVersion("cluster.x-k8s.io/v1beta2")
		u.SetKind("MachineDeployment")
		u.SetNamespace("tenant-a")
		u.SetName("web-a")
		u.SetLabels(map[string]string{labelClusterName: "web", labelDeploymentName: "a"})
		return u
	}
	cases := []struct {
		name     string
		old, new map[string]any
		live     int64
		want     int    // vCPUs reserved after the update
		refusal  string // or the reason it is refused for
	}{
		{"larger machines for the 10 it has", web(nil, 4, true), web(nil, 64, true), 10, 4 + 11*64, ""},
		{"larger machines for the 10 it is about to have", web(10, 4, true), web(nil, 64, true), 3, 4 + 11*64, ""},
		{"larger machines while the last change is pending", web(nil, 4, false), web(nil, 64, false), 3, 0, reasonChangePending},
		{"no growth while the last change is pending", web(nil, 4, false), web(nil, 4, false), 3, 48, ""},
		{"replicas set while the last change is pending", web(10, 4, false), web(10, 64, false), 3, 4 + 11*64, ""},
		{"larger machines while the autoscaler may scale up", upTo10, web(nil, 64, true), 3, 4 + 11*64, ""},
		{"replicas left unset", web(10, 4, true), web(nil, 4, true), 10, 48, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := handle(t, quotaPause(t, kurnikv1.Quota{VCPUs: 4 + 11*64, MemoryGiB: 100000, DiskGiB: 100000, Clusters: 1},
				nil, md(c.live)), admissionv1.Update, c.old, c.new)
			if c.refusal != "" {
				if r.Allowed || !strings.Contains(r.Result.Message, c.refusal) {
					t.Fatalf("allowed %v (%v), want refusal %s", r.Allowed, r.Result, c.refusal)
				}
				return
			}
			got := res
			if p := reservedPatch(r); p != "" {
				if err := json.Unmarshal([]byte(p), &got); err != nil {
					t.Fatal(err)
				}
			}
			if !r.Allowed || got.VCPUs != c.want {
				t.Fatalf("allowed %v (%v), reserved %d vCPUs, want %d", r.Allowed, r.Result, got.VCPUs, c.want)
			}
		})
	}
}

func TestWaitingClustersAreLimited(t *testing.T) {
	existing := func(waiting, granted int) []client.Object {
		out := make([]client.Object, 0, waiting+granted)
		for i := range waiting {
			out = append(out, &unstructured.Unstructured{Object: sized(fmt.Sprintf("waiting-%d", i), 1, "")})
		}
		for i := range granted {
			out = append(out, &unstructured.Unstructured{Object: sized(fmt.Sprintf("granted-%d", i), 1, reservation(1))})
		}
		return out
	}
	cases := []struct {
		name                    string
		quota, waiting, granted int
		refused                 bool
	}{
		{"below the least limit", 1, 9, 1, false},
		{"at the least limit", 1, 10, 0, true},
		{"granted clusters do not count", 20, 5, 20, false},
		{"below twice the quota", 20, 39, 0, false},
		{"at twice the quota", 20, 40, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: c.quota}, nil,
				existing(c.waiting, c.granted)...)
			r := handle(t, p, admissionv1.Create, nil, sized("web", 1, ""))
			if r.Allowed == c.refused {
				t.Fatalf("allowed %v (%v), want refused %v", r.Allowed, r.Result, c.refused)
			}
			if c.refused && !strings.HasPrefix(r.Result.Message, reasonTooManyWaiting) {
				t.Fatalf("message %q", r.Result.Message)
			}
		})
	}
	// Clusters being deleted count, and a create of a name that exists is
	// left to fail as such.
	objs := existing(10, 0)
	now := metav1.Now()
	objs[0].SetDeletionTimestamp(&now)
	objs[0].SetFinalizers([]string{"kurnik.run/test"})
	least := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 1}, nil, objs...)
	if r := handle(t, least, admissionv1.Create, nil, sized("web", 1, "")); r.Allowed {
		t.Fatal("clusters being deleted do not count")
	}
	if r := handle(t, least, admissionv1.Create, nil, sized("waiting-1", 1, "")); !r.Allowed {
		t.Fatalf("a create of an existing name was refused: %v", r.Result)
	}
	// A tenant at the limit can still change and shrink what it has.
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 1}, nil, existing(10, 0)...)
	if r := handle(t, p, admissionv1.Update, sized("waiting-0", 2, ""), sized("waiting-0", 1, "")); !r.Allowed {
		t.Fatalf("an update was refused: %v", r.Result)
	}
}
