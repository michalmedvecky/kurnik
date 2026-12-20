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
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Stable reasons of the Cluster policy refusals (console contract, section
// 6; conventions, section 7).
const (
	reasonReservedName      = "[ReservedName]"
	reasonNameTooLong       = "[NameTooLong]"
	reasonPlatformClassOnly = "[PlatformClassOnly]"
	reasonPlatformField     = "[PlatformField]"
	reasonNotGranted        = "[NotGranted]"
)

// maxClusterName is the longest cluster name: VM names and tags are derived
// from it.
const maxClusterName = 32

// refFields are the references Cluster API's topology controller writes from
// the class. A user who set them would bring objects the class did not make,
// such as a ProxmoxCluster with credentials of their own choosing.
var refFields = []string{"infrastructureRef", "controlPlaneRef"}

// denial joins every broken rule into one refusal (conventions, section 7:
// one refusal lists every rule the request breaks).
func denial(broken []string) string { return strings.Join(broken, " ") }

// createRules lists every rule a new Cluster breaks that can be decided from
// the object alone.
func createRules(u *unstructured.Unstructured) []string {
	var broken []string
	name := u.GetName()
	if strings.HasPrefix(name, "kurnik-") || strings.HasPrefix(name, "proxmox-") {
		broken = append(broken, fmt.Sprintf("%s Cluster %q: names starting with kurnik- or proxmox- are reserved "+
			"for the platform. Choose another name.", reasonReservedName, name))
	}
	if len(name) > maxClusterName {
		broken = append(broken, fmt.Sprintf("%s Cluster %q: the name has %d characters and at most %d are allowed, "+
			"because VM names and tags are derived from it. Choose a shorter name.",
			reasonNameTooLong, name, len(name), maxClusterName))
	}
	broken = append(broken, topologyRules(u)...)
	for _, f := range refFields {
		if _, found, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", f); found {
			broken = append(broken, fmt.Sprintf("%s Cluster %q sets spec.%s, which the platform fills in from the "+
				"class. Remove spec.%s and apply the cluster again.", reasonPlatformField, name, f, f))
		}
	}
	for _, k := range sortedKeys(u.GetAnnotations()) {
		if strings.HasPrefix(k, platformPrefix) && k != annotationPausedByPlatform {
			broken = append(broken, fmt.Sprintf("%s Cluster %q sets annotation %s, which only the platform sets. "+
				"Remove it and apply the cluster again.", reasonPlatformField, name, k))
		}
	}
	return broken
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
	broken = append(broken, topologyRules(newU)...)
	for _, f := range refFields {
		o, _, _ := unstructured.NestedFieldNoCopy(oldU.Object, "spec", f)
		n, found, _ := unstructured.NestedFieldNoCopy(newU.Object, "spec", f)
		// A reference left out is put back (restoreRefs), as a client-side
		// apply of the user's own file leaves it out.
		if found && !reflect.DeepEqual(o, n) {
			broken = append(broken, fmt.Sprintf("%s Cluster %q changes spec.%s, which the platform fills in from "+
				"the class. Leave it as it is.", reasonPlatformField, name, f))
		}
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

// restoreRefs puts back the references an update left out and reports
// whether it did.
func restoreRefs(oldU, newU *unstructured.Unstructured) bool {
	restored := false
	for _, f := range refFields {
		o, foundOld, _ := unstructured.NestedFieldCopy(oldU.Object, "spec", f)
		if _, foundNew, _ := unstructured.NestedFieldNoCopy(newU.Object, "spec", f); foundOld && !foundNew {
			_ = unstructured.SetNestedField(newU.Object, o, "spec", f)
			restored = true
		}
	}
	return restored
}

// sortedKeys returns the keys of m in order, so a refusal reads the same
// every time.
func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}
