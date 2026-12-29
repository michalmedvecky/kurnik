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
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

const reasonOIDC = "[IdentityProvider]"

// clusterOIDC is what of the class variable oidc the platform decides when the
// issuer is the installation's.
type clusterOIDC struct {
	IssuerURL string `json:"issuerURL"`
	ClientID  string `json:"clientID"`
	Limit     int64  `json:"maxTokenLifetimeMinutes"`
}

// readClusterOIDC returns the Cluster's variable oidc, or nil without one.
func readClusterOIDC(u *unstructured.Unstructured) (*clusterOIDC, error) {
	v := topologyVariable(u, controller.VariableOIDC)
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	o := &clusterOIDC{}
	return o, json.Unmarshal(b, o)
}

// checkOIDC keeps the client ID and the limit on a token's life as the
// platform set them in every cluster that uses the installation's identity
// provider (decision 0040). Owners may use a provider of their own instead,
// and administrators may change both. A missing limit is filled in; filled
// says so. oldU is nil on create.
func (p ClusterPause) checkOIDC(ctx context.Context, req admission.Request, oldU, newU *unstructured.Unstructured) (filled bool, denied string, err error) {
	if platformAdmin(req.UserInfo) {
		return false, "", nil
	}
	if changedOIDCOverride(oldU, newU) || oldU != nil && className(oldU) != className(newU) && len(oidcOverrides(newU)) > 0 {
		return false, reasonOIDC + " Variable oidc is of the whole cluster: set it in spec.topology.variables, " +
			"and remove its override of the control plane or of a node pool.", nil
	}
	now, err := readClusterOIDC(newU)
	if err != nil {
		return false, fmt.Sprintf("%s Variable oidc cannot be read: %v.", reasonOIDC, err), nil
	}
	if now == nil || now.IssuerURL == "" {
		return false, "", nil // Cluster API refuses one without an issuer
	}
	before := &clusterOIDC{}
	if oldU != nil {
		if o, err := readClusterOIDC(oldU); err == nil && o != nil {
			before = o
		}
	}
	// Another class may know the limit when the present one does not. A granted
	// cluster gets it from the operator during its move.
	waits := oldU != nil && oldU.GetAnnotations()[controller.AnnotationGranted] != annotationTrue
	if *now == *before && (!waits || className(oldU) == className(newU)) {
		return false, "", nil
	}
	inst, err := controller.ReadInstallation(ctx, p.Reader)
	if err != nil {
		return false, "", err
	}
	if now.IssuerURL != inst.OIDCIssuer {
		return false, "", nil
	}
	if inst.OIDCErr != nil {
		return false, fmt.Sprintf("%s The installation's identity provider is not usable: %v; a platform administrator "+
			"corrects it with kurnik init --oidc-...", reasonOIDC, inst.OIDCErr), nil
	}
	t, err := p.tenantOf(ctx, req.Namespace)
	if err != nil || t == nil {
		return false, "", err
	}
	cc, missing, err := p.readClass(ctx, className(newU))
	if err != nil || missing != "" {
		return false, missing, err
	}
	want := clusterOIDC{ClientID: inst.OIDC.ForTenant(t).ClientID}
	takesLimit := controller.ClassDeclares(cc, controller.VariableOIDC, controller.FieldTokenLifetime)
	if takesLimit {
		want.Limit = inst.OIDC.MaxTokenLifetimeMinutes
	}
	// What the cluster has stays good, also when the installation has other
	// settings by now.
	if before.IssuerURL == now.IssuerURL {
		if now.ClientID == before.ClientID {
			want.ClientID = before.ClientID
		}
		if takesLimit {
			want.Limit = cmp.Or(before.Limit, want.Limit)
		}
	}
	if msg := clientRefusal(inst, t, now, want.ClientID); msg != "" {
		return false, msg, nil
	}
	if now.Limit == want.Limit {
		return false, "", nil
	}
	if now.Limit != 0 {
		return false, fmt.Sprintf("%s The limit on a token's life at the platform's identity provider is the platform's: "+
			"oidc.%s is %d, not %d. Leave the field out, or ask a platform administrator to change it.",
			reasonOIDC, controller.FieldTokenLifetime, want.Limit, now.Limit), nil
	}
	return true, "", setTokenLimit(newU, want.Limit)
}

// clientRefusal says why a cluster of the tenant cannot have the client ID it
// asks for at the platform's identity provider, or "".
func clientRefusal(inst controller.Installation, t *kurnikv1.Tenant, now *clusterOIDC, want string) string {
	if msg := inst.SharesConsoleClient(t); msg != "" && now.ClientID == inst.ConsoleClientID {
		return fmt.Sprintf("%s The %s.", reasonOIDC, msg)
	}
	if now.ClientID == want {
		return ""
	}
	return fmt.Sprintf("%s Clusters of tenant %s use client ID %q at the platform's identity provider %s, not %q. "+
		"Set oidc.clientID to %q, or use a provider of your own.", reasonOIDC, t.Name, want, now.IssuerURL, now.ClientID, want)
}

// setTokenLimit writes the limit into the Cluster's variable oidc.
func setTokenLimit(u *unstructured.Unstructured, limit int64) error {
	vars, _, err := unstructured.NestedSlice(u.Object, "spec", "topology", "variables")
	if err != nil {
		return err
	}
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == controller.VariableOIDC {
			if value, ok := m["value"].(map[string]any); ok {
				value[controller.FieldTokenLifetime] = limit
			}
		}
	}
	return unstructured.SetNestedSlice(u.Object, vars, "spec", "topology", "variables")
}

// oidcOverrides returns the overrides of the variable oidc by part: the name
// of a node pool, or "" for the control plane.
func oidcOverrides(u *unstructured.Unstructured) map[string]any {
	out := map[string]any{}
	if u == nil {
		return out
	}
	mds, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "workers", "machineDeployments")
	for _, p := range overrideLists(u) {
		part := ""
		if p[0] == "md" {
			i, _ := strconv.Atoi(p[1])
			md, _ := mds[i].(map[string]any)
			part, _ = md["name"].(string)
		}
		for _, v := range overrides(u, p) {
			if m, ok := v.(map[string]any); ok && m["name"] == controller.VariableOIDC {
				out[part] = m["value"]
			}
		}
	}
	return out
}

// changedOIDCOverride tells whether an update adds or changes an override of
// the variable oidc for a part of the cluster.
func changedOIDCOverride(oldU, newU *unstructured.Unstructured) bool {
	had := oidcOverrides(oldU)
	for part, value := range oidcOverrides(newU) {
		if old, ok := had[part]; !ok || !reflect.DeepEqual(old, value) {
			return true
		}
	}
	return false
}
