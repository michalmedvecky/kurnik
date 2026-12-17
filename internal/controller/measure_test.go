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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

func TestNodeResourcesAndPoolUsage(t *testing.T) {
	nodes := []proxmox.NodeResource{
		{Name: "pve1", Online: true, CPUs: 64, MemoryBytes: 256*gib + 100},
		{Name: "pve2", Online: true, CPUs: 32, MemoryBytes: 128 * gib},
	}
	vms := []proxmox.VMResource{
		{VMID: 7300, Node: "pve1", Pool: "kurnik-abcde-a", CPUs: 2, MemoryBytes: 4 * gib, Tags: []string{"kurnik-abcde"}},
		{VMID: 7301, Node: "pve1", Pool: "kurnik-abcde-a", CPUs: 4, MemoryBytes: 8*gib + 1, Tags: []string{"kurnik-abcde"}},
		{VMID: 7001, Node: "pve1", Pool: "kurnik-images", CPUs: 2, MemoryBytes: 2 * gib, Template: true, Tags: []string{"kurnik-abcde"}},
		{VMID: 2001, Node: "pve1", Pool: "dev", CPUs: 16, MemoryBytes: 64 * gib},
		{VMID: 7400, Node: "pve1", Pool: "kurnik-zzzzz-b", CPUs: 8, MemoryBytes: 8 * gib, Tags: []string{"kurnik-zzzzz"}},
	}
	got := nodeResources(nodes, vms, installationTag("abcde"), []string{"pve1"})
	if len(got) != 1 || got[0].Name != "pve1" || got[0].MemoryGiB != 256 || got[0].AllocatedVCPUs != 6 || got[0].AllocatedMemoryGiB != 13 {
		t.Fatalf("node resources = %+v, want pve1 only, 6 vCPUs and 13 GiB of this installation's VMs", got)
	}
	if all := nodeResources(nodes, vms, installationTag("abcde"), nil); len(all) != 2 || all[1].AllocatedVCPUs != 0 {
		t.Fatalf("all nodes = %+v", all)
	}
	cpus, mem := poolUsage(vms, "kurnik-abcde-a")
	if cpus != 6 || mem != 12*gib+1 {
		t.Fatalf("pool usage = %d vCPUs, %d bytes", cpus, mem)
	}
}

func TestMeasureTenant(t *testing.T) {
	answers := map[string]string{
		"/api2/json/cluster/resources": `[{"type":"qemu","vmid":7300,"node":"pve1","pool":"kurnik-abcde-a","maxcpu":2,"maxmem":4294967296},
			{"type":"storage","storage":"san","shared":1}]`,
		"/api2/json/nodes/pve1/storage/san/content": `[{"volid":"san:vm-7300-disk-0","vmid":7300,"size":42949672960}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[r.URL.Path]
		if !ok {
			http.Error(w, "{}", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"data":` + body + `}`))
	}))
	defer srv.Close()
	px := &proxmox.Client{BaseURL: srv.URL, HTTP: srv.Client()}
	env := &kurnikv1.ProxmoxEnvironment{Spec: kurnikv1.ProxmoxEnvironmentSpec{Nodes: []string{"pve1"}}}
	tn := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: kurnikv1.TenantSpec{Storage: []string{"san"}}}
	tn.Status.Proxmox.VMIDRange = &kurnikv1.Range{Start: 7300, End: 7399}
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	measureTenant(context.Background(), px, env, tn, "kurnik-abcde-a", t0)
	m := tn.Status.Usage.Measured
	if m == nil || m.VCPUs != 2 || m.MemoryGiB != 4 || m.DiskGiB != 40 ||
		!meta.IsStatusConditionTrue(tn.Status.Conditions, ConditionUsageMeasured) {
		t.Fatalf("measured = %+v, conditions %+v", m, tn.Status.Conditions)
	}

	// Within the interval nothing is read again.
	delete(answers, "/api2/json/cluster/resources")
	measureTenant(context.Background(), px, env, tn, "kurnik-abcde-a", t0.Add(time.Minute))
	if !meta.IsStatusConditionTrue(tn.Status.Conditions, ConditionUsageMeasured) {
		t.Fatal("measured again within the interval")
	}

	// After it, a failure keeps the last value and says so, without
	// Proxmox details.
	measureTenant(context.Background(), px, env, tn, "kurnik-abcde-a", t0.Add(10*time.Minute))
	c := meta.FindStatusCondition(tn.Status.Conditions, ConditionUsageMeasured)
	if c == nil || c.Status != metav1.ConditionFalse || tn.Status.Usage.Measured.VCPUs != 2 ||
		!tn.Status.Usage.MeasuredTime.Time.Equal(t0) {
		t.Fatalf("after a failure: condition %+v, usage %+v", c, tn.Status.Usage)
	}
	if strings.Contains(c.Message, "pve1") || strings.Contains(c.Message, "/cluster") || !strings.Contains(c.Message, "2026-12-16T12:00:00Z") {
		t.Errorf("message %q", c.Message)
	}
}

func TestWriteUsageKeepsMeasured(t *testing.T) {
	s := testScheme(t)
	at := metav1.Now()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"},
		Status: kurnikv1.TenantStatus{Usage: &kurnikv1.TenantUsage{
			Measured: &kurnikv1.MeasuredUsage{VCPUs: 10}, MeasuredTime: &at}}}
	cl := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&kurnikv1.Tenant{}).WithObjects(tenant).Build()
	r := &ClusterReconciler{Client: cl, APIReader: cl}
	if err := r.writeUsage(context.Background(), "team-a", TenantNamespace("team-a")); err != nil {
		t.Fatal(err)
	}
	var got kurnikv1.Tenant
	if err := cl.Get(context.Background(), client.ObjectKey{Name: "team-a"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Usage.Measured == nil || got.Status.Usage.Measured.VCPUs != 10 || got.Status.Usage.MeasuredTime == nil {
		t.Fatalf("the cluster controller dropped the measurement: %+v", got.Status.Usage)
	}
}

func TestPoolUsageSkipsPlaceholders(t *testing.T) {
	vms := []proxmox.VMResource{
		{VMID: 7301, Pool: "p", CPUs: 4, MemoryBytes: 8 << 30},
		{VMID: 7390, Pool: "p", CPUs: 1, MemoryBytes: 16 << 20, Tags: []string{"kurnik-x7k2p", proxmox.TagPlaceholder}},
		{VMID: 7001, Pool: "p", CPUs: 2, Template: true},
	}
	if cpus, mem := poolUsage(vms, "p"); cpus != 4 || mem != 8<<30 {
		t.Errorf("usage = %d CPUs, %d bytes", cpus, mem)
	}
}
