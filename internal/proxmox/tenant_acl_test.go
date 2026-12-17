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

package proxmox

import "testing"

// Sys.Audit on / or a node opens the task log of every tenant and of the
// platform (decision 0023, item 3): only CAPMOX may hold it.
func TestTaskLogOnlyForCAPMOX(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates",
		Storage: []string{"san"}, ControllerVMIDs: []int{7390}, Zone: "kurnik", VnetPrefix: "k"}
	for comp, list := range p.acls() {
		for _, a := range list {
			if (a.path == "/" || a.path == pathNodes) && comp != ComponentCAPMOX {
				t.Errorf("%s is granted %s on %s, which shows the task log", comp, a.role, a.path)
			}
		}
	}
	for comp := range p.revoked() {
		if comp == ComponentCAPMOX {
			t.Error("CAPMOX's audit grant is revoked; it needs node status")
		}
	}
	if len(p.revoked()[ComponentCSI]) != 2 || len(p.revoked()[ComponentCCM]) != 2 {
		t.Errorf("revoked = %v", p.revoked())
	}
}
