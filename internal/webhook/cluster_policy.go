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
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// Stable reasons of the Cluster policy refusals (console contract, section
// 6; conventions, section 7).
const (
	reasonReservedName      = "[ReservedName]"
	reasonNameTooLong       = "[NameTooLong]"
	reasonPlatformClassOnly = "[PlatformClassOnly]"
	reasonPlatformField     = "[PlatformField]"
	reasonNotGranted        = "[NotGranted]"
	reasonEtcdBackup        = "[EtcdBackup]"
)

// maxClusterName is the longest cluster name: VM names and tags are derived
// from it.
const maxClusterName = 32

// platformFields are the fields of a Cluster's spec that Cluster API writes:
// the references its topology controller makes from the class, and the API
// endpoint, copied from the ProxmoxCluster. A user who set them would bring
// objects the class did not make, such as a ProxmoxCluster with credentials
// of their own choosing, or have the platform's controllers call an address
// that is not the cluster's.
var platformFields = []string{"infrastructureRef", "controlPlaneRef", "controlPlaneEndpoint"}

// platformField returns the value of one of platformFields, or nil when it
// is missing or empty.
func platformField(u *unstructured.Unstructured, f string) any {
	v, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", f)
	if m, ok := v.(map[string]any); ok {
		for _, x := range m {
			if x != nil && !reflect.ValueOf(x).IsZero() {
				return v
			}
		}
		return nil
	}
	return v
}

// platformLabels are the labels the operator sets on a granted Cluster: its
// tenant, its class release's add-on set and its monitoring credential.
var platformLabels = []string{controller.LabelTenant, controller.LabelAddonSet, controller.LabelMonitoringCluster}

// generatedSuffix is how many characters the API server appends to
// metadata.generateName.
const generatedSuffix = 5

// denial joins every broken rule into one refusal (conventions, section 7:
// one refusal lists every rule the request breaks).
func denial(broken []string) string { return strings.Join(broken, " ") }

// createRules lists every rule a new Cluster breaks that can be decided from
// the object alone.
func createRules(u *unstructured.Unstructured) []string {
	var broken []string
	name, length := u.GetName(), len(u.GetName())
	if name == "" {
		// The API server makes the name from generateName after this webhook.
		name = u.GetGenerateName()
		length = len(name) + generatedSuffix
	}
	if strings.HasPrefix(name, "kurnik-") || strings.HasPrefix(name, "proxmox-") {
		broken = append(broken, fmt.Sprintf("%s Cluster %q: names starting with kurnik- or proxmox- are reserved "+
			"for the platform. Choose another name.", reasonReservedName, name))
	}
	if length > maxClusterName {
		broken = append(broken, fmt.Sprintf("%s Cluster %q: the name has %d characters and at most %d are allowed, "+
			"because VM names and tags are derived from it. Choose a shorter name.",
			reasonNameTooLong, name, length, maxClusterName))
	}
	if controller.Hosted(u) && strings.Contains(name, ".") {
		broken = append(broken, fmt.Sprintf("%s Cluster %q: a hosted cluster's name cannot contain a dot, because "+
			"Services are named after it. Choose another name.", reasonReservedName, name))
	}
	broken = append(broken, topologyRules(u)...)
	broken = append(broken, topologyMetadataRules(u)...)
	broken = append(broken, poolBoundsRules(nil, u)...)
	for _, f := range platformFields {
		if platformField(u, f) != nil {
			broken = append(broken, fmt.Sprintf("%s Cluster %q sets spec.%s, which the platform fills in from the "+
				"class. Remove spec.%s and apply the cluster again.", reasonPlatformField, name, f, f))
		}
	}
	for _, k := range sortedKeys(u.GetAnnotations()) {
		if strings.HasPrefix(k, platformPrefix) && k != annotationPausedByPlatform && !ownersAnnotation(k) {
			broken = append(broken, fmt.Sprintf("%s Cluster %q sets annotation %s, which only the platform sets. "+
				"Remove it and apply the cluster again.", reasonPlatformField, name, k))
		}
	}
	for _, k := range platformLabels {
		if _, found := u.GetLabels()[k]; found {
			broken = append(broken, fmt.Sprintf("%s Cluster %q sets label %s, which only the platform sets. "+
				"Remove it and apply the cluster again.", reasonPlatformField, name, k))
		}
	}
	for _, k := range []string{controller.AnnotationRestoreSnapshot, controller.AnnotationRestoreConfirm} {
		if _, found := u.GetAnnotations()[k]; found {
			broken = append(broken, refuseRestore(u, "is new and cannot be restored from a snapshot; only the cluster that a snapshot is of can. "+
				"Remove annotation %s and apply the cluster again.", k))
		}
	}
	return append(broken, backupRules(u)...)
}

// ownersAnnotation tells whether a kurnik.run/ annotation is the cluster
// owner's to set.
func ownersAnnotation(k string) bool {
	switch k {
	case controller.AnnotationBackupHours, controller.AnnotationBackupKeep,
		controller.AnnotationRestoreSnapshot, controller.AnnotationRestoreConfirm,
		controller.AnnotationDeleteRetained:
		return true
	}
	return false
}

// backupRules refuses a backup schedule that cannot be read.
func backupRules(u *unstructured.Unstructured) []string {
	if _, _, err := controller.BackupSchedule(u); err != nil {
		return []string{fmt.Sprintf("%s Cluster %q: %s. Remove it for kurnik's own schedule.", reasonEtcdBackup, u.GetName(),
			strings.ReplaceAll(err.Error(), "\n", "; "))}
	}
	return nil
}

// topologyRules refuses a Cluster without a managed topology and one whose
// class is not the platform's. Quota is reserved per Cluster from its
// topology, and only the platform's classes give a cluster its tenant's
// network, VMID range and credentials.
func topologyRules(u *unstructured.Unstructured) []string {
	name := u.GetName()
	classRef, found, _ := unstructured.NestedMap(u.Object, "spec", "topology", "classRef")
	if className, _ := classRef["name"].(string); !found || className == "" {
		return []string{fmt.Sprintf("%s Cluster %q has no managed topology (spec.topology.classRef), so the "+
			"platform can neither reserve quota for it nor give it the tenant's network and credentials. Set "+
			"spec.topology.classRef to a class in namespace %s; kubectl get clusterclasses -n %s lists them.",
			reasonManagedTopologyOnly, name, ClassNamespace, ClassNamespace)}
	}
	if ns, _ := classRef["namespace"].(string); ns != ClassNamespace {
		return []string{fmt.Sprintf("%s Cluster %q uses a class from namespace %q; only the platform's classes "+
			"in %s apply the tenant's network, VMID range and credentials. Set spec.topology.classRef.namespace "+
			"to %s.", reasonPlatformClassOnly, name, ns, ClassNamespace, ClassNamespace)}
	}
	return nil
}

// machineLabels are the labels by which Cluster API, and the operator, tell
// which cluster, control plane or pool a machine belongs to, and whether it is
// new or leaving.
var machineLabels = []string{labelClusterName, labelTopologyOwned, labelDeploymentName,
	"cluster.x-k8s.io/control-plane", "cluster.x-k8s.io/control-plane-name",
	"cluster.x-k8s.io/deployment-name", "cluster.x-k8s.io/set-name",
	labelNodeLeaving, labelNodeSettled}

// labelNodeLeaving marks a node about to be removed; it announces no
// LoadBalancer address. On a whole pool it would silence the addresses.
const labelNodeLeaving = "node.cluster.x-k8s.io/kurnik-leaving"

// labelNodeSettled marks a worker that may announce LoadBalancer addresses. On
// a whole pool it would let workers do so before their network works.
const labelNodeSettled = "node.cluster.x-k8s.io/kurnik-settled"

// kamajiPrefix starts the labels and annotations Kamaji acts on. Its Cluster
// API provider copies those of a control plane to Kamaji's object, where one
// pauses it, also its deletion.
const kamajiPrefix = "kamaji.clastix.io/"

// annotationPaused stops Cluster API's controllers on the object that has it.
const annotationPaused = "cluster.x-k8s.io/paused"

// deletionHooks are annotation prefixes that hold back a machine's deletion
// until the annotation is taken off the machine, which its owner cannot do.
var deletionHooks = []string{"pre-drain.delete.hook.machine.cluster.x-k8s.io",
	"pre-terminate.delete.hook.machine.cluster.x-k8s.io"}

// topologyMetadataRules refuses what must not reach the control plane, the
// worker pools and their machines through the metadata of the topology:
// Cluster API's own labels, a pause of one part, and hooks that keep machines
// from being deleted. With the last two a part no longer follows the Cluster
// that reserves its quota.
func topologyMetadataRules(u *unstructured.Unstructured) []string {
	var broken []string
	check := func(part string, obj map[string]any, path ...string) {
		labels, _, _ := unstructured.NestedMap(obj, append(path, "labels")...)
		for _, k := range machineLabels {
			if _, found := labels[k]; found {
				broken = append(broken, fmt.Sprintf("%s Cluster %q sets label %s in the metadata of %s, which only "+
					"the platform and Cluster API set. Remove it.", reasonPlatformField, u.GetName(), k, part))
			}
		}
		for _, k := range slices.Sorted(maps.Keys(labels)) {
			if strings.HasPrefix(k, kamajiPrefix) {
				broken = append(broken, fmt.Sprintf("%s Cluster %q sets label %s in the metadata of %s, which only "+
					"the platform sets. Remove it.", reasonPlatformField, u.GetName(), k, part))
			}
		}
		annotations, _, _ := unstructured.NestedMap(obj, append(path, "annotations")...)
		if _, found := annotations[annotationPaused]; found {
			broken = append(broken, fmt.Sprintf("%s Cluster %q pauses %s with annotation %s; a part of a cluster "+
				"cannot be paused. Remove it, or pause the whole cluster with spec.paused.",
				reasonPlatformField, u.GetName(), part, annotationPaused))
		}
		for _, k := range slices.Sorted(maps.Keys(annotations)) {
			if strings.HasPrefix(k, kamajiPrefix) {
				broken = append(broken, fmt.Sprintf("%s Cluster %q sets annotation %s in the metadata of %s, which "+
					"only the platform sets. Remove it.", reasonPlatformField, u.GetName(), k, part))
			}
			if slices.ContainsFunc(deletionHooks, func(h string) bool { return strings.HasPrefix(k, h) }) {
				broken = append(broken, fmt.Sprintf("%s Cluster %q sets annotation %s in the metadata of %s; its "+
					"machines could then never be deleted. Remove it.", reasonPlatformField, u.GetName(), k, part))
			}
		}
	}
	check("the control plane", u.Object, "spec", "topology", "controlPlane", "metadata")
	mds, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "workers", "machineDeployments")
	for _, x := range mds {
		if md, ok := x.(map[string]any); ok {
			check(fmt.Sprintf("worker pool %q", md["name"]), md, "metadata")
		}
	}
	return broken
}

// poolBoundsRules refuses autoscaler bounds that do not work, on pools that
// are new or whose size settings changed: with one such pool the autoscaler stops for the whole
// cluster, or it and Cluster API set the pool's size in turns. A pool a
// cluster has had since before this rule does not hold up its other changes.
// Bounds that are not numbers are the quota's to report.
func poolBoundsRules(oldU, newU *unstructured.Unstructured) []string {
	pools := func(u *unstructured.Unstructured) map[string]map[string]any {
		out := map[string]map[string]any{}
		if u == nil {
			return out
		}
		mds, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "workers", "machineDeployments")
		for _, x := range mds {
			if md, ok := x.(map[string]any); ok {
				name, _ := md["name"].(string)
				out[name] = md
			}
		}
		return out
	}
	var broken []string
	olds, news := pools(oldU), pools(newU)
	for _, name := range slices.Sorted(maps.Keys(news)) {
		md := news[name]
		lo, hasMin, _ := unstructured.NestedString(md, "metadata", "annotations", annotationMinSize)
		hi, hasMax, _ := unstructured.NestedString(md, "metadata", "annotations", annotationMaxSize)
		if (!hasMin && !hasMax) || (olds[name] != nil && samePoolSize(olds[name], md)) {
			continue
		}
		refuse := func(what string) {
			broken = append(broken, fmt.Sprintf("%s Cluster %q, worker pool %q: %s", reasonInvalidTopology, newU.GetName(), name, what))
		}
		if !hasMin || !hasMax {
			refuse(fmt.Sprintf("autoscaling needs both a minimum and a maximum. Set the annotations %s and %s, or neither.",
				annotationMinSize, annotationMaxSize))
			continue
		}
		loN, errLo := strconv.Atoi(lo)
		hiN, errHi := strconv.Atoi(hi)
		if errLo == nil && errHi == nil && (hiN < 1 || loN > hiN) {
			refuse(fmt.Sprintf("the autoscaler's minimum is %d and its maximum %d. Set a maximum of at least 1 and "+
				"not below the minimum.", loN, hiN))
		}
		if replicas, set := md["replicas"]; set && replicas != nil {
			refuse("it sets replicas and autoscaler bounds, so its size would be set back each time it is scaled. " +
				"Remove replicas, or both annotations.")
		}
	}
	return broken
}

// samePoolSize reports whether two versions of a pool have the same bounds and
// replicas.
func samePoolSize(a, b map[string]any) bool {
	for _, path := range [][]string{{"replicas"}, {"metadata", "annotations", annotationMinSize},
		{"metadata", "annotations", annotationMaxSize}} {
		x, _, _ := unstructured.NestedFieldNoCopy(a, path...)
		y, _, _ := unstructured.NestedFieldNoCopy(b, path...)
		if !reflect.DeepEqual(x, y) {
			return false
		}
	}
	return true
}

// updateRules lists every rule an update breaks that can be decided from the
// old and new object alone: what only the platform may write. Without them a
// tenant owner, who may update its Clusters, could grant itself, move its
// VMIDs or point the volume cleanup at another tenant's volumes.
func updateRules(oldU, newU *unstructured.Unstructured, restoreKurnik bool) []string {
	var broken []string
	name := newU.GetName()
	if k := changedPlatformAnnotation(oldU.GetAnnotations(), newU.GetAnnotations()); k != "" {
		broken = append(broken, fmt.Sprintf("%s Cluster %q changes annotation %s, which only the platform sets. "+
			"Leave it as it is.", reasonPlatformField, name, k))
	}
	for _, k := range platformLabels {
		// One left out is put back, like the platform's fields.
		o, had := oldU.GetLabels()[k]
		if n, has := newU.GetLabels()[k]; has && (!had || o != n) {
			broken = append(broken, fmt.Sprintf("%s Cluster %q changes label %s, which only the platform sets. "+
				"Leave it as it is.", reasonPlatformField, name, k))
		}
	}
	broken = append(broken, backupRules(newU)...)
	broken = append(broken, topologyRules(newU)...)
	broken = append(broken, topologyMetadataRules(newU)...)
	broken = append(broken, poolBoundsRules(oldU, newU)...)
	for _, f := range platformFields {
		// A field left out is put back (restorePlatformFields), as a
		// client-side apply of the user's own file leaves it out.
		if n := platformField(newU, f); n != nil && !reflect.DeepEqual(platformField(oldU, f), n) {
			broken = append(broken, fmt.Sprintf("%s Cluster %q changes spec.%s, which the platform fills in from "+
				"the class. Leave it as it is.", reasonPlatformField, name, f))
		}
	}
	if had, has := hostedAPIPort(oldU), hostedAPIPort(newU); had != 0 && has != 0 && had != has {
		broken = append(broken, fmt.Sprintf("%s Cluster %q changes spec.clusterNetwork.apiServerPort, which the "+
			"platform gives a hosted cluster. Leave it out, or at %d.", reasonPlatformField, name, had))
	}
	if !restoreKurnik && !reflect.DeepEqual(kurnikVariable(oldU), kurnikVariable(newU)) {
		broken = append(broken, fmt.Sprintf("%s Cluster %q changes the topology variable kurnik, which only the "+
			"platform sets. Leave it as it is.", reasonPlatformField, name))
	}
	if !reflect.DeepEqual(kurnikOverrides(oldU), kurnikOverrides(newU)) {
		broken = append(broken, fmt.Sprintf("%s Cluster %q overrides the variable kurnik for the control plane or "+
			"a worker pool; only the platform sets it. Remove the override.", reasonPlatformField, name))
	}
	oldPaused, _, _ := unstructured.NestedBool(oldU.Object, "spec", "paused")
	newPaused, _, _ := unstructured.NestedBool(newU.Object, "spec", "paused")
	if oldPaused && !newPaused && oldU.GetAnnotations()[platformPrefix+"granted"] != annotationTrue {
		broken = append(broken, fmt.Sprintf("%s Cluster %q stays paused until the platform grants it. Its "+
			"conditions say why it is waiting.", reasonNotGranted, name))
	}
	return broken
}

// restorePlatformFields puts back the fields and labels of the platform that
// an update left out, and reports whether it did.
func restorePlatformFields(oldU, newU *unstructured.Unstructured) bool {
	restored := false
	for _, f := range platformFields {
		if platformField(oldU, f) != nil && platformField(newU, f) == nil {
			v, _, _ := unstructured.NestedFieldCopy(oldU.Object, "spec", f)
			_ = unstructured.SetNestedField(newU.Object, v, "spec", f)
			restored = true
		}
	}
	if had := hostedAPIPort(oldU); had != 0 && hostedAPIPort(newU) == 0 {
		_ = unstructured.SetNestedField(newU.Object, had, "spec", "clusterNetwork", "apiServerPort")
		restored = true
	}
	for _, k := range platformLabels {
		o, had := oldU.GetLabels()[k]
		if _, has := newU.GetLabels()[k]; had && !has {
			labels := newU.GetLabels()
			if labels == nil {
				labels = map[string]string{}
			}
			labels[k] = o
			newU.SetLabels(labels)
			restored = true
		}
	}
	return restored
}

// hostedAPIPort is the API server port the platform gave a granted hosted
// cluster, or 0. Other clusters may set the field, which changes nothing.
func hostedAPIPort(u *unstructured.Unstructured) int64 {
	if !controller.Hosted(u) || u.GetAnnotations()[controller.AnnotationGranted] != annotationTrue {
		return 0
	}
	p, _, _ := unstructured.NestedInt64(u.Object, "spec", "clusterNetwork", "apiServerPort")
	return p
}

// sortedKeys returns the keys of m in order, so a refusal reads the same
// every time.
func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}
