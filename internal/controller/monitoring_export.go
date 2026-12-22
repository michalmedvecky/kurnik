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
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// Labels and annotations of Cluster API machine deployments.
const (
	labelDeploymentName = "topology.cluster.x-k8s.io/deployment-name"
	annotationMaxSize   = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size"
	// resourceClusters is the quota resource "clusters" in metric labels.
	resourceClusters = "clusters"
	// labelCluster is the metric label that names a cluster, as the
	// collector in the class sets it.
	labelCluster = "cluster"
	// States of kurnik_cluster_machines_stuck.
	stuckStarting = "starting"
	stuckDeleting = "deleting"
)

var (
	gvkMachineDeploymentList = schema.GroupVersionKind{Group: groupCAPI, Version: versionV1beta2, Kind: "MachineDeploymentList"}
	gvkMachineList           = schema.GroupVersionKind{Group: groupCAPI, Version: versionV1beta2, Kind: "MachineList"}
)

// GaugePusher writes platform gauges into a tenant's metrics.
type GaugePusher interface {
	PushGauges(ctx context.Context, tenant string, now time.Time, gauges []monitoring.Gauge) error
}

// MonitoringExporter reports, every Interval, what only the management
// cluster knows into each tenant's metrics (contract section 7a): the
// quota and what the tenant's clusters reserve, clusters with a pending
// refusal, each node pool's size against its autoscaling maximum, the
// machines of each cluster by phase, and whether the cloud and CSI
// controllers the operator runs for each cluster are available. The
// default alerts use them.
type MonitoringExporter struct {
	Client   client.Client
	Mimir    GaugePusher
	Interval time.Duration
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machinedeployments;machines,verbs=get;list;watch

// NeedLeaderElection: only the elected operator writes.
func (e *MonitoringExporter) NeedLeaderElection() bool { return true }

// Start runs until ctx ends; it runs only on the elected operator.
func (e *MonitoringExporter) Start(ctx context.Context) error {
	interval := e.Interval
	if interval <= 0 {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			e.exportAll(ctx, time.Now())
		}
	}
}

func (e *MonitoringExporter) exportAll(ctx context.Context, now time.Time) {
	log := logf.FromContext(ctx).WithName("monitoring-export")
	var ns corev1.Namespace
	if err := e.Client.Get(ctx, client.ObjectKey{Name: MonitoringNamespace}, &ns); apierrors.IsNotFound(err) {
		return // managed monitoring not installed
	}
	var tenants kurnikv1.TenantList
	if err := e.Client.List(ctx, &tenants); err != nil {
		log.Error(err, "listing tenants")
		return
	}
	for i := range tenants.Items {
		t := &tenants.Items[i]
		if !monitoring.Enabled(t) {
			continue
		}
		gauges, err := e.gauges(ctx, t, now)
		if err != nil {
			// The quota and refusals still go out without the rest.
			log.Error(err, "clusters of the tenant not read in full", "tenant", t.Name)
		}
		if err := e.Mimir.PushGauges(ctx, monitoring.TenantID(t), now, gauges); err != nil {
			log.Error(err, "platform metrics not written", "tenant", t.Name)
		}
	}
}

// gauges are a tenant's platform metrics.
func (e *MonitoringExporter) gauges(ctx context.Context, t *kurnikv1.Tenant, now time.Time) ([]monitoring.Gauge, error) {
	var out []monitoring.Gauge
	var reserved kurnikv1.Quota
	if t.Status.Usage != nil {
		reserved = t.Status.Usage.Reserved
	}
	for _, q := range []struct {
		resource        string
		quota, reserved int
	}{
		{"vcpus", t.Spec.Quota.VCPUs, reserved.VCPUs},
		{"memory_gib", t.Spec.Quota.MemoryGiB, reserved.MemoryGiB},
		{"disk_gib", t.Spec.Quota.DiskGiB, reserved.DiskGiB},
		{resourceClusters, t.Spec.Quota.Clusters, reserved.Clusters},
	} {
		l := map[string]string{"resource": q.resource}
		out = append(out,
			monitoring.Gauge{Name: "kurnik_tenant_quota", Labels: l, Value: float64(q.quota)},
			monitoring.Gauge{Name: "kurnik_tenant_reserved", Labels: l, Value: float64(q.reserved)})
	}
	for _, c := range t.Status.Clusters {
		if c.Reason != "" {
			out = append(out, monitoring.Gauge{Name: "kurnik_cluster_refused",
				Labels: map[string]string{labelCluster: c.Name, "reason": c.Reason}, Value: 1})
		}
	}
	backups, err := backupGauges(ctx, e.Client, t, now)
	out = append(out, backups...)
	if err != nil {
		return out, err
	}
	ns := TenantNamespace(t.Name)
	// The Proxmox controllers the operator runs per cluster (spec section 5).
	var deps appsv1.DeploymentList
	if err := e.Client.List(ctx, &deps, client.InNamespace(ns), client.HasLabels{LabelClusterName}); err != nil {
		return out, err
	}
	for _, d := range deps.Items {
		comp := ""
		for _, c := range []string{proxmox.ComponentCCM, proxmox.ComponentCSI} {
			if d.Name == d.Labels[LabelClusterName]+"-proxmox-"+c {
				comp = c
			}
		}
		if comp == "" || !d.DeletionTimestamp.IsZero() {
			continue
		}
		available := 0.0
		if d.Status.AvailableReplicas > 0 {
			available = 1
		}
		out = append(out, monitoring.Gauge{Name: "kurnik_cluster_controller_available",
			Labels: map[string]string{labelCluster: d.Labels[LabelClusterName], "component": comp}, Value: available})
	}
	// Machines per cluster and phase.
	machines := &unstructured.UnstructuredList{}
	machines.SetGroupVersionKind(gvkMachineList)
	if err := e.Client.List(ctx, machines, client.InNamespace(ns)); err != nil {
		return out, err
	}
	type key struct{ cluster, phase string }
	phases := map[key]int{}
	// stuck counts machines that should have finished by now: not running
	// 30 minutes after they were created, or still there an hour after
	// their deletion began. A rolling update has machines in other phases
	// for longer than that, but each one only briefly. (An older machine
	// out of Running counts at once: the classes replace machines rather
	// than update them in place, so that is a failure.)
	stuck := map[key]int{}
	for _, m := range machines.Items {
		cluster := m.GetLabels()[LabelClusterName]
		if cluster == "" {
			continue
		}
		phase, _, _ := unstructured.NestedString(m.Object, "status", "phase")
		if phase == "" {
			phase = "Pending"
		}
		phases[key{cluster, phase}]++
		stuck[key{cluster, stuckStarting}] += 0
		stuck[key{cluster, stuckDeleting}] += 0
		switch {
		case m.GetDeletionTimestamp() != nil:
			if now.Sub(m.GetDeletionTimestamp().Time) > time.Hour {
				stuck[key{cluster, stuckDeleting}]++
			}
		case phase != "Running" && now.Sub(m.GetCreationTimestamp().Time) > 30*time.Minute:
			stuck[key{cluster, stuckStarting}]++
		}
	}
	for k, n := range phases {
		out = append(out, monitoring.Gauge{Name: "kurnik_cluster_machines",
			Labels: map[string]string{labelCluster: k.cluster, "phase": k.phase}, Value: float64(n)})
	}
	for k, n := range stuck {
		out = append(out, monitoring.Gauge{Name: "kurnik_cluster_machines_stuck",
			Labels: map[string]string{labelCluster: k.cluster, "state": k.phase}, Value: float64(n)})
	}
	mds := &unstructured.UnstructuredList{}
	mds.SetGroupVersionKind(gvkMachineDeploymentList)
	if err := e.Client.List(ctx, mds, client.InNamespace(ns)); err != nil {
		return out, err
	}
	for _, md := range mds.Items {
		cluster, pool := md.GetLabels()[LabelClusterName], md.GetLabels()[labelDeploymentName]
		if cluster == "" || pool == "" || !md.GetDeletionTimestamp().IsZero() {
			continue
		}
		l := map[string]string{labelCluster: cluster, "pool": pool}
		replicas, found, _ := unstructured.NestedInt64(md.Object, "spec", "replicas")
		if !found {
			replicas = 1
		}
		out = append(out, monitoring.Gauge{Name: "kurnik_pool_replicas", Labels: l, Value: float64(replicas)})
		if maxSize, err := strconv.Atoi(md.GetAnnotations()[annotationMaxSize]); err == nil {
			out = append(out, monitoring.Gauge{Name: "kurnik_pool_max_replicas", Labels: l, Value: float64(maxSize)})
		}
	}
	return out, nil
}
