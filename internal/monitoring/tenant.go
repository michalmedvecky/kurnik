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

package monitoring

import kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"

// TenantID is a Tenant's Mimir tenant id: its name and UID, so a Tenant
// created again under the same name never sees the old one's data.
// The operator and the gateway both use it.
func TenantID(t *kurnikv1.Tenant) string {
	return t.Name + "_" + string(t.UID)
}

// Enabled says whether the tenant gets managed monitoring: it is not being
// deleted and its series quota is above zero.
func Enabled(t *kurnikv1.Tenant) bool {
	s := t.Spec.Quota.Metrics.ActiveSeries
	return t.DeletionTimestamp.IsZero() && t.UID != "" && s != nil && *s > 0
}
