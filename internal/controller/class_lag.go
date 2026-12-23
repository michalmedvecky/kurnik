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

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/mod/semver"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

// A fix to a class is a new release, and a cluster gets it only when it is
// moved there (decision 0018). This file shows which clusters are behind.

// Labels every ClusterClass of a release carries (console contract C5).
const (
	LabelClassFamily = "kurnik.run/class-family"
	LabelRelease     = "kurnik.run/release"
)

var gvkClusterClass = schema.GroupVersionKind{Group: groupCAPI, Version: versionV1beta2, Kind: "ClusterClass"}

// classMetadata is a ClusterClass without its content: labels are enough.
func classMetadata() *metav1.PartialObjectMetadata {
	cc := &metav1.PartialObjectMetadata{}
	cc.SetGroupVersionKind(gvkClusterClass)
	return cc
}

// newerClasses maps each class installed to the newest release of its family,
// when that is newer than its own. A class without a family or release, such
// as an administrator's own, is not in it.
func newerClasses(ctx context.Context, r client.Reader) (map[string]string, error) {
	all := &metav1.PartialObjectMetadataList{}
	all.SetGroupVersionKind(gvkClusterClass.GroupVersion().WithKind("ClusterClassList"))
	if err := r.List(ctx, all, client.InNamespace(SystemNamespace)); err != nil {
		return nil, err
	}
	newest := map[string]*metav1.PartialObjectMetadata{}
	for i := range all.Items {
		cc := &all.Items[i]
		family, release := cc.Labels[LabelClassFamily], cc.Labels[LabelRelease]
		if family == "" || !semver.IsValid(release) || !cc.DeletionTimestamp.IsZero() {
			continue
		}
		if n := newest[family]; n == nil || newerClass(cc, n) {
			newest[family] = cc
		}
	}
	out := map[string]string{}
	for _, cc := range all.Items {
		if n := newest[cc.Labels[LabelClassFamily]]; n != nil && semver.IsValid(cc.Labels[LabelRelease]) &&
			semver.Compare(n.Labels[LabelRelease], cc.Labels[LabelRelease]) > 0 {
			out[cc.Name] = n.Name
		}
	}
	return out, nil
}

// newerClass orders releases. Of two with the same number kurnik's own counts,
// not a copy, and then the first by name: the order of a list is random.
func newerClass(a, b *metav1.PartialObjectMetadata) bool {
	if c := semver.Compare(a.Labels[LabelRelease], b.Labels[LabelRelease]); c != 0 {
		return c > 0
	}
	own := func(cc *metav1.PartialObjectMetadata) bool {
		return cc.Name == cc.Labels[LabelClassFamily]+"-"+cc.Labels[LabelRelease]
	}
	if own(a) != own(b) {
		return own(a)
	}
	return a.Name < b.Name
}

// oneClusterPerTenant maps a changed ClusterClass to one Cluster in each
// namespace: reconciling it writes the status of all the tenant's clusters.
func (r *ClusterReconciler) oneClusterPerTenant(ctx context.Context, _ client.Object) []ctrl.Request {
	all := &unstructured.UnstructuredList{}
	all.SetGroupVersionKind(gvkCluster)
	if err := r.List(ctx, all); err != nil {
		logf.FromContext(ctx).Error(err, "listing the clusters after a class changed")
		return nil
	}
	seen := map[string]bool{}
	var out []ctrl.Request
	for i := range all.Items {
		if c := &all.Items[i]; !seen[c.GetNamespace()] {
			seen[c.GetNamespace()] = true
			out = append(out, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
		}
	}
	return out
}

// ClassCollector counts the clusters per class in the operator's metrics.
// Reader is the manager's cache, which every scrape reads.
type ClassCollector struct{ Reader client.Reader }

var clustersPerClass = prometheus.NewDesc("kurnik_clusters",
	"Clusters per cluster class; outdated is true when a newer release of the class is installed.",
	[]string{"class", "outdated"}, nil)

// Describe implements prometheus.Collector.
func (ClassCollector) Describe(ch chan<- *prometheus.Desc) { ch <- clustersPerClass }

// Collect implements prometheus.Collector.
func (c ClassCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Without an answer the series is missing; the other metrics still go out.
	newer, err := newerClasses(ctx, c.Reader)
	if err != nil {
		logf.Log.Error(err, "classes not read for kurnik_clusters")
		return
	}
	all := &unstructured.UnstructuredList{}
	all.SetGroupVersionKind(gvkCluster)
	if err := c.Reader.List(ctx, all); err != nil {
		logf.Log.Error(err, "clusters not read for kurnik_clusters")
		return
	}
	count := map[string]int{}
	for _, cl := range all.Items {
		class, _, _ := unstructured.NestedString(cl.Object, "spec", "topology", "classRef", "name")
		count[class]++
	}
	for class, n := range count {
		ch <- prometheus.MustNewConstMetric(clustersPerClass, prometheus.GaugeValue, float64(n),
			class, strconv.FormatBool(newer[class] != ""))
	}
}
