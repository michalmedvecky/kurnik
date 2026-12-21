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

// Go native fuzz tests. `go test` runs their seeds; to fuzz one, for example:
//
//	go test ./internal/webhook -run '^$' -fuzz '^FuzzWorstCase$' -fuzztime 1m

import (
	"context"
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// fuzzCluster is a cluster with one control plane and one pool, sized from
// the fuzzer's numbers.
func fuzzCluster(cpReplicas, replicas int64, maxSize string, vcpus, mem, disk int64) *unstructured.Unstructured {
	c := sized("web", replicas, "")
	topo := c["spec"].(map[string]any)["topology"].(map[string]any)
	topo["controlPlane"] = map[string]any{"replicas": cpReplicas}
	topo["variables"] = []any{map[string]any{"name": "workerSize",
		"value": map[string]any{"vcpus": vcpus, "memoryGiB": mem, "diskGiB": disk}}}
	if maxSize != "" {
		md := topo["workers"].(map[string]any)["machineDeployments"].([]any)[0].(map[string]any)
		md["metadata"] = map[string]any{"annotations": map[string]any{annotationMaxSize: maxSize}}
	}
	return &unstructured.Unstructured{Object: c}
}

// FuzzWorstCase checks the quota arithmetic: a reservation is never negative
// and never smaller than the exact amount, and when the numbers cannot be
// counted the cluster is refused rather than wrapped to a small reservation.
func FuzzWorstCase(f *testing.F) {
	f.Add(int64(1), int64(2), "", int64(4), int64(8), int64(60))
	f.Add(int64(3), int64(0), "5", int64(64), int64(512), int64(2000))
	f.Add(int64(1), int64(1), "4611686018427387903", int64(4), int64(8), int64(60))
	f.Add(int64(1), int64(2147483647), "", int64(math.MaxInt64), int64(1), int64(1))
	f.Add(int64(0), int64(-1), "-3", int64(0), int64(-1), int64(1))
	f.Add(int64(math.MaxInt64), int64(1), "x", int64(1), int64(1), int64(1))
	f.Fuzz(func(t *testing.T, cpReplicas, replicas int64, maxSize string, vcpus, mem, disk int64) {
		u := fuzzCluster(cpReplicas, replicas, maxSize, vcpus, mem, disk)
		q, err := controller.WorstCase(u, nil)
		// Which inputs are invalid, and the exact worst case in arbitrary
		// precision: control plane at the default size, the pool at the
		// larger of replicas and max-size.
		pool := replicas
		invalid := cpReplicas < 1 || cpReplicas > math.MaxInt32 || replicas < 0 ||
			vcpus < 1 || mem < 1 || disk < 1
		if maxSize != "" {
			v, perr := strconv.Atoi(maxSize)
			invalid = invalid || perr != nil || v < 0
			pool = max(pool, int64(v))
		}
		invalid = invalid || pool > math.MaxInt32
		if invalid {
			if err == nil {
				t.Fatalf("invalid input accepted: %+v", q)
			}
			return
		}
		n := big.NewInt(pool + 1)
		cp := big.NewInt(cpReplicas + 1)
		tooLarge := false
		exact := make([]*big.Int, 0, 3)
		for _, c := range []struct{ cp, pool int64 }{{2, vcpus}, {4, mem}, {40, disk}} {
			want := new(big.Int).Mul(cp, big.NewInt(c.cp))
			want.Add(want, new(big.Int).Mul(n, big.NewInt(c.pool)))
			tooLarge = tooLarge || want.Cmp(big.NewInt(math.MaxInt64)) > 0
			exact = append(exact, want)
		}
		if tooLarge {
			if err == nil {
				t.Fatalf("an amount past MaxInt was accepted: %+v", q)
			}
			return
		}
		if err != nil {
			t.Fatalf("valid input refused: %v", err)
		}
		if q.Clusters != 1 {
			t.Fatalf("clusters %d", q.Clusters)
		}
		for i, got := range []int{q.VCPUs, q.MemoryGiB, q.DiskGiB} {
			if big.NewInt(int64(got)).Cmp(exact[i]) != 0 {
				t.Fatalf("reservation %d, exact %s (%+v)", got, exact[i], q)
			}
		}
	})
}

// FuzzQuotaComparison checks that the quota comparison agrees with exact
// arithmetic for every non-negative amount, where a plain sum could wrap.
func FuzzQuotaComparison(f *testing.F) {
	f.Add(0, 0, 0)
	f.Add(10, 5, 15)
	f.Add(math.MaxInt, 1, math.MaxInt)
	f.Add(1, math.MaxInt, 0)
	f.Fuzz(func(t *testing.T, others, want, quota int) {
		if others < 0 || want < 0 || quota < 0 {
			return
		}
		sum := new(big.Int).Add(big.NewInt(int64(others)), big.NewInt(int64(want)))
		if got, exact := exceeds(others, want, quota), sum.Cmp(big.NewInt(int64(quota))) > 0; got != exact {
			t.Fatalf("exceeds(%d, %d, %d) = %v, want %v", others, want, quota, got, exact)
		}
		q := kurnikv1.Quota{VCPUs: quota, MemoryGiB: quota, DiskGiB: quota, Clusters: quota}
		o := kurnikv1.Quota{VCPUs: others, MemoryGiB: others, DiskGiB: others, Clusters: others}
		w := kurnikv1.Quota{VCPUs: want, MemoryGiB: want, DiskGiB: want, Clusters: want}
		if (overQuota(o, w, q) != "") != exceeds(others, want, quota) {
			t.Fatalf("overQuota disagrees with exceeds for %d, %d, %d", others, want, quota)
		}
		left := remaining(o, q)
		if left.VCPUs < 0 || left.VCPUs > quota {
			t.Fatalf("remaining %d of %d", left.VCPUs, quota)
		}
	})
}

// admissionSeeds are request bodies the decode fuzzers start from.
func admissionSeeds(f *testing.F) {
	for _, s := range []any{
		sized("web", 2, reservation(2)),
		sized("web", 4, ""),
		proxmoxCluster(map[string]any{"name": "proxmox-capmox", "namespace": "tenant-b"}),
		machineDeployment(true, "web", "pool-1", 3),
	} {
		b, _ := json.Marshal(s)
		f.Add(b, b, uint8(0))
		f.Add(b, b, uint8(1))
	}
	f.Add([]byte(`{}`), []byte(`null`), uint8(1))
	f.Add([]byte(`{"spec":{"topology":{"workers":{"machineDeployments":[1,"x",null]}}}}`), []byte(`{}`), uint8(1))
	f.Add([]byte(`{"metadata":{"annotations":{"kurnik.run/granted":"true","kurnik.run/reserved":"{"}}}`),
		[]byte(`{"metadata":{"annotations":{"kurnik.run/granted":"true","kurnik.run/reserved":"{"}}}`), uint8(1))
	f.Add([]byte(`{"spec":{"credentialsRef":[{"credentialsRef":{"namespace":{}}}]}}`), []byte(``), uint8(0))
	f.Add([]byte(`{"kind":"ProxmoxClusterTemplate","spec":{"template":{"spec":{"credentialsRef":{"namespace":"tenant-b"}}}}}`),
		[]byte(``), uint8(0))
}

func fuzzRequest(obj, old []byte, op uint8) admission.Request {
	ops := []admissionv1.Operation{admissionv1.Create, admissionv1.Update, admissionv1.Delete}
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: ops[int(op)%len(ops)], Namespace: "tenant-a", Name: "web",
		Object: runtime.RawExtension{Raw: obj}, OldObject: runtime.RawExtension{Raw: old},
	}}
}

// FuzzClusterAdmission feeds arbitrary bodies to the Cluster webhook: it
// must never panic, and a body it cannot decode is never allowed.
func FuzzClusterAdmission(f *testing.F) {
	admissionSeeds(f)
	f.Fuzz(func(t *testing.T, obj, old []byte, op uint8) {
		req := fuzzRequest(obj, old, op)
		r := testPause(t).Handle(context.Background(), req)
		if req.Operation == admissionv1.Delete {
			return
		}
		if r.Allowed && !json.Valid(obj) {
			t.Fatalf("an undecodable body was allowed: %q", obj)
		}
	})
}

// FuzzMachineAdmission does the same for worker pools.
func FuzzMachineAdmission(f *testing.F) {
	admissionSeeds(f)
	f.Fuzz(func(t *testing.T, obj, old []byte, op uint8) {
		req := fuzzRequest(obj, old, op)
		reader := testPause(t).Reader
		r := MachineQuota{Reader: reader}.Handle(context.Background(), req)
		if r.Allowed && !json.Valid(obj) {
			t.Fatalf("an undecodable body was allowed: %q", obj)
		}
	})
}

// FuzzCredentialsAdmission checks that the credentials webhook never panics,
// never allows what it cannot decode, and refuses every body whose
// spec.credentialsRef names another namespace.
func FuzzCredentialsAdmission(f *testing.F) {
	admissionSeeds(f)
	f.Fuzz(func(t *testing.T, obj, old []byte, op uint8) {
		r := CredentialsNamespace{}.Handle(context.Background(), fuzzRequest(obj, old, op))
		if r.Allowed && !json.Valid(obj) {
			t.Fatalf("an undecodable body was allowed: %q", obj)
		}
		u := &unstructured.Unstructured{}
		if u.UnmarshalJSON(obj) != nil {
			return
		}
		for _, path := range [][]string{{"spec", "credentialsRef"}, {"spec", "template", "spec", "credentialsRef"}} {
			ns, found, err := unstructured.NestedString(u.Object, append(path, "namespace")...)
			if err == nil && found && ns != "" && ns != "tenant-a" && r.Allowed {
				t.Fatalf("a credentialsRef into namespace %q at %v was allowed", ns, path)
			}
		}
	})
}

// FuzzClusterPartsAdmission feeds arbitrary deletions to the cluster-parts
// webhook: it must never panic, and never allows what it cannot decode.
func FuzzClusterPartsAdmission(f *testing.F) {
	admissionSeeds(f)
	f.Fuzz(func(t *testing.T, obj, old []byte, op uint8) {
		req := fuzzRequest(obj, old, op)
		req.Operation = admissionv1.Delete
		req.OldObject = runtime.RawExtension{Raw: old}
		r := ClusterParts{Reader: testPause(t).Reader}.Handle(context.Background(), req)
		if r.Allowed && !json.Valid(old) {
			t.Fatalf("an undecodable body was allowed: %q", old)
		}
	})
}
