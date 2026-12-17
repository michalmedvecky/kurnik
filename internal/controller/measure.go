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
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

const gib = int64(1) << 30

// ConditionUsageMeasured on a Tenant is False when what runs on Proxmox
// could not be read (console contract, C1).
const ConditionUsageMeasured = "UsageMeasured"

// installationTag is the Proxmox tag on every VM of an installation.
func installationTag(id string) string { return "kurnik-" + id }

// nodeResources is the capacity of each node and what the installation's
// VMs take of it (console contract, C3). only limits it to the
// environment's nodes, when set.
func nodeResources(nodes []proxmox.NodeResource, vms []proxmox.VMResource, tag string, only []string) []kurnikv1.NodeResources {
	out := make([]kurnikv1.NodeResources, 0, len(nodes))
	for _, n := range nodes {
		if len(only) > 0 && !slices.Contains(only, n.Name) {
			continue
		}
		r := kurnikv1.NodeResources{Name: n.Name, Online: n.Online, VCPUs: n.CPUs, MemoryGiB: int(n.MemoryBytes / gib)}
		var mem int64
		for _, v := range vms {
			if v.Node == n.Name && !v.Template && slices.Contains(v.Tags, tag) {
				r.AllocatedVCPUs += v.CPUs
				mem += v.MemoryBytes
			}
		}
		r.AllocatedMemoryGiB = int(ceilDiv(mem, gib))
		out = append(out, r)
	}
	return out
}

// poolUsage sums vCPUs and memory of the VMs in a pool, templates excluded.
func poolUsage(vms []proxmox.VMResource, pool string) (int, int64) {
	var cpus int
	var mem int64
	for _, v := range vms {
		// A placeholder VM is never started: it holds no quota.
		if v.Pool == pool && !v.Template && !slices.Contains(v.Tags, proxmox.TagPlaceholder) {
			cpus += v.CPUs
			mem += v.MemoryBytes
		}
	}
	return cpus, mem
}

func ceilDiv(a, b int64) int64 { return (a + b - 1) / b }

// measureInterval is how often a tenant's usage is read from Proxmox at
// most; the tenant controller requeues every ten minutes.
const measureInterval = 5 * time.Minute

// measureTenant reads what runs on Proxmox for the tenant into its status
// and sets UsageMeasured. It reads at most once per measureInterval, and a
// failure keeps the last measurement.
func measureTenant(ctx context.Context, px *proxmox.Client, env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant, pool string, now time.Time) {
	if t.Status.Usage == nil {
		t.Status.Usage = &kurnikv1.TenantUsage{}
	}
	u := t.Status.Usage
	if u.MeasuredTime != nil && now.Sub(u.MeasuredTime.Time) < measureInterval &&
		meta.IsStatusConditionTrue(t.Status.Conditions, ConditionUsageMeasured) {
		return
	}
	fail := func(err error) {
		logf.FromContext(ctx).Error(err, "measuring tenant usage", "tenant", t.Name)
		// The Proxmox error names nodes and storages; owners read this
		// message, so it stays general (console contract, section 3).
		setCond(&t.Status.Conditions, t.Generation, ConditionUsageMeasured, false, "MeasurementFailed",
			fmt.Sprintf("What tenant %q uses on Proxmox could not be read, so the measured usage is from %s. "+
				"The reserved amounts still apply; a platform administrator can find the cause in the operator's log.",
				t.Name, measuredWhen(u.MeasuredTime)))
	}
	rng := t.Status.Proxmox.VMIDRange
	if rng == nil {
		return
	}
	res, err := px.Resources(ctx)
	if err != nil {
		fail(err)
		return
	}
	cpus, mem := poolUsage(res.VMs, pool)
	nodes := env.Spec.Nodes
	if len(nodes) == 0 {
		nodes = env.Status.Nodes
	}
	disk, err := px.VolumeBytes(ctx, nodes, t.Spec.Storage, res, rng.Start, rng.End)
	if err != nil {
		fail(err)
		return
	}
	at := metav1.NewTime(now)
	u.Measured = &kurnikv1.MeasuredUsage{VCPUs: cpus, MemoryGiB: int(ceilDiv(mem, gib)), DiskGiB: int(ceilDiv(disk, gib))}
	u.MeasuredTime = &at
	setCond(&t.Status.Conditions, t.Generation, ConditionUsageMeasured, true, "Measured", "")
}

func measuredWhen(t *metav1.Time) string {
	if t == nil {
		return "no earlier time"
	}
	return t.UTC().Format(time.RFC3339)
}
