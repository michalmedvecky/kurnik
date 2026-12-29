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
	"reflect"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// Owners of a tenant, and nobody else, may read that tenant's metrics
// through the read API (monitoring contract section 8); removing an owner
// removes their access, and deleting the Tenant removes the grant.
func TestTenantMetricsReaderRole(t *testing.T) {
	ctx := context.Background()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a", UID: "0f8fad5b-d9cb-469f-a165-70867728950e"},
		Spec: kurnikv1.TenantSpec{Owners: []string{"group:team-a-owners", "user:alice"}}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tenant).Build()
	r := &TenantReconciler{Client: cl}
	if err := r.ensureOwnerRBAC(ctx, tenant, "tenant-team-a", Installation{}); err != nil {
		t.Fatal(err)
	}

	// Owners say which cluster has a retained volume, and may delete it.
	var owner rbacv1.Role
	if err := cl.Get(ctx, client.ObjectKey{Namespace: "tenant-team-a", Name: "kurnik:tenant-owner"}, &owner); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(owner.Rules, func(p rbacv1.PolicyRule) bool {
		return slices.Equal(p.Resources, []string{"retainedvolumes"}) && slices.Contains(p.Verbs, "patch") &&
			slices.Contains(p.Verbs, "delete") && !slices.Contains(p.Verbs, "create")
	}) {
		t.Errorf("owners' rights: %+v", owner.Rules)
	}

	var role rbacv1.ClusterRole
	if err := cl.Get(ctx, client.ObjectKey{Name: "kurnik:tenant-metrics-reader:team-a"}, &role); err != nil {
		t.Fatal(err)
	}
	want := []rbacv1.PolicyRule{{APIGroups: []string{monitoring.APIGroup}, Resources: []string{"tenants/prometheus"},
		ResourceNames: []string{"team-a"}, Verbs: []string{"get"}}}
	if !reflect.DeepEqual(role.Rules, want) {
		t.Errorf("rules %+v, want only get on tenants/prometheus of team-a", role.Rules)
	}
	ownedByTenant(t, role.OwnerReferences, tenant)

	var rb rbacv1.ClusterRoleBinding
	if err := cl.Get(ctx, client.ObjectKey{Name: "kurnik:tenant-metrics-reader:team-a"}, &rb); err != nil {
		t.Fatal(err)
	}
	if rb.RoleRef.Kind != "ClusterRole" || rb.RoleRef.Name != role.Name {
		t.Errorf("binding refers to %+v", rb.RoleRef)
	}
	wantSubjects := []rbacv1.Subject{
		{Kind: "Group", APIGroup: rbacv1.GroupName, Name: "team-a-owners"},
		{Kind: "User", APIGroup: rbacv1.GroupName, Name: "alice"},
	}
	if !reflect.DeepEqual(rb.Subjects, wantSubjects) {
		t.Errorf("subjects %+v, want %+v", rb.Subjects, wantSubjects)
	}
	ownedByTenant(t, rb.OwnerReferences, tenant)

	// An owner removed loses the grant.
	tenant.Spec.Owners = []string{"group:team-a-owners"}
	if err := r.ensureOwnerRBAC(ctx, tenant, "tenant-team-a", Installation{}); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, client.ObjectKey{Name: rb.Name}, &rb); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rb.Subjects, wantSubjects[:1]) {
		t.Errorf("after removing alice: subjects %+v", rb.Subjects)
	}
}

func ownedByTenant(t *testing.T, refs []metav1.OwnerReference, tenant *kurnikv1.Tenant) {
	t.Helper()
	for _, o := range refs {
		if o.Kind == "Tenant" && o.Name == tenant.Name && o.UID == tenant.UID {
			return
		}
	}
	t.Errorf("not owned by Tenant %s: %+v", tenant.Name, refs)
}
