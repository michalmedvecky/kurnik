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

import (
	"net/url"
	"testing"
)

func testGuard() *Guard {
	return &Guard{
		Prefix: "kurnik-x7k2p-", VnetPrefix: "kx7k", Zone: "tenants",
		VMIDMin: 104000, VMIDMax: 104999,
		SharedStorage: []string{"san", "nfs_share", "ceph.pool"}, TemplatePool: "kurnik-templates",
		BootstrapOwners: map[string]string{"kurnik-x7k2p-bs-1": "team-a"},
		Bridges:         []string{"localnetwork/vmbr0"},
	}
}

func v(kv ...string) url.Values {
	out := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

func TestGuard(t *testing.T) {
	g := testGuard()
	cases := []struct {
		name, method, path string
		params             url.Values
		allow              bool
	}{
		{"read anything", "GET", "/nodes/pve1/qemu/100/config", nil, true},
		{"own pool", "POST", "/pools", v("poolid", "kurnik-x7k2p-team-a"), true},
		{"foreign pool", "POST", "/pools", v("poolid", "dev"), false},
		{"other installation's pool", "DELETE", "/pools/kurnik-aaaaa-team-a", nil, false},
		{"parent pool", "POST", "/pools", v("poolid", "kurnik-x7k2p"), true},
		{"own nested pool", "POST", "/pools", v("poolid", "kurnik-x7k2p/team-a"), true},
		{"nested pool of another installation", "DELETE", "/pools", v("poolid", "kurnik-aaaaa/team-a"), false},
		{"nested pool under a longer parent", "POST", "/pools", v("poolid", "kurnik-x7k2pz/team-a"), false},
		{"moving VMs into own nested pool", "PUT", "/pools", v("poolid", "kurnik-x7k2p/volume_owners", "vms", "104990", "allow-move", "1"), true},
		{"moving a foreign VM into own nested pool", "PUT", "/pools", v("poolid", "kurnik-x7k2p/volume_owners", "vms", "2001", "allow-move", "1"), false},
		{"moving own and foreign VMs", "PUT", "/pools", v("poolid", "kurnik-x7k2p/team-a", "vms", "104990,2001"), false},
		{"repeated VM lists", "PUT", "/pools", url.Values{"poolid": {"kurnik-x7k2p/team-a"}, "vms": {"104990", "2001"}}, false},
		{"repeated pool IDs", "PUT", "/pools", url.Values{"poolid": {"kurnik-x7k2p/team-a", "dev"}, "vms": {"104990"}}, false},
		{"storage into own pool", "PUT", "/pools", v("poolid", "kurnik-x7k2p/team-a", "storage", "san"), false},
		{"moving VMs into a foreign pool", "PUT", "/pools", v("poolid", "dev", "vms", "104990", "allow-move", "1"), false},
		{"VM into own nested pool", "POST", "/nodes/pve1/qemu", v("vmid", "104990", "pool", "kurnik-x7k2p/volume_owners"), true},
		{"VM into a foreign nested pool", "POST", "/nodes/pve1/qemu", v("vmid", "104990", "pool", "dev/x"), false},
		{"ACL on own nested pool", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p/team-a", "roles", "kurnik-x7k2p-capmox-vm", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), true},
		{"ACL on another tenant's nested pool", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p/team-b", "roles", "kurnik-x7k2p-capmox-vm", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"ACL on the parent pool", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p", "roles", "kurnik-x7k2p-capmox-vm", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"ACL on the volume owners pool", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p/volume_owners", "roles", "kurnik-x7k2p-csi-vm", "tokens", "kurnik-x7k2p-team-a@pve!csi"), false},
		{"ACL on the reserved templates sub-pool", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p/templates", "roles", "kurnik-x7k2p-capmox-vm", "tokens", "kurnik-x7k2p-templates@pve!capmox"), false},
		{"ACL on a pool nested deeper", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p/team-a/x", "roles", "kurnik-x7k2p-capmox-vm", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"own user", "POST", "/access/users", v("userid", "kurnik-x7k2p-team-a@pve"), true},
		{"own user into own groups", "PUT", "/access/users/kurnik-x7k2p-team-a_csi@pve", v("groups", "kurnik-x7k2p-csi,kurnik-x7k2p-storage-san"), true},
		{"own user into a foreign group", "PUT", "/access/users/kurnik-x7k2p-team-a_csi@pve", v("groups", "kurnik-x7k2p-csi,admins"), false},
		{"own user into an unlisted storage's group", "PUT", "/access/users/kurnik-x7k2p-team-a_csi@pve", v("groups", "kurnik-x7k2p-storage-notenv"), false},
		{"own user into another own group", "PUT", "/access/users/kurnik-x7k2p-team-a_csi@pve", v("groups", "kurnik-x7k2p-team-b"), false},
		{"storage group on its storage", "PUT", "/access/acl", v("path", "/storage/san", "roles", "kurnik-x7k2p-space", "groups", "kurnik-x7k2p-storage-san"), true},
		{"storage group, ID with underscore", "PUT", "/access/acl", v("path", "/storage/nfs_share", "roles", "kurnik-x7k2p-space", "groups", "kurnik-x7k2p-storage-nfs_share"), true},
		{"storage group, ID with dot", "PUT", "/access/acl", v("path", "/storage/ceph.pool", "roles", "kurnik-x7k2p-space", "groups", "kurnik-x7k2p-storage-ceph.pool"), true},
		{"storage group on another storage", "PUT", "/access/acl", v("path", "/storage/san", "roles", "kurnik-x7k2p-space", "groups", "kurnik-x7k2p-storage-nfs_share"), false},
		{"own volume on a storage with underscore", "DELETE", "/nodes/pve1/storage/nfs_share/content/nfs_share:vm-104999-pvc-1", nil, true},
		{"own user, other realm", "POST", "/access/users", v("userid", "kurnik-x7k2p-team-a@pam"), false},
		{"foreign user", "DELETE", "/access/users/platform-admin@pve", nil, false},
		{"own token", "POST", "/access/users/kurnik-x7k2p-team-a@pve/token/capmox", v("privsep", "1"), true},
		{"foreign token", "DELETE", "/access/users/root@pam/token/x", nil, false},
		{"own role", "POST", "/access/roles", v("roleid", "kurnik-x7k2p-capmox"), true},
		{"built-in role", "PUT", "/access/roles/PVEVMAdmin", v("privs", "Sys.Modify"), false},
		{"ACL on own pool", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-a", "roles", "kurnik-x7k2p-capmox-vm", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), true},
		{"PVEVMAdmin on own pool, which holds the firewall privilege", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-a", "roles", "PVEVMAdmin", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"taking the old PVEVMAdmin grant away", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-a", "roles", "PVEVMAdmin", "tokens", "kurnik-x7k2p-team-a@pve!capmox", "delete", "1"), true},
		{"Administrator on own pool", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-a", "roles", "Administrator", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"VM admin on template pool", "PUT", "/access/acl", v("path", "/pool/kurnik-templates", "roles", "PVEVMAdmin", "users", "kurnik-x7k2p-team-a@pve"), false},
		{"datastore admin on listed storage", "PUT", "/access/acl", v("path", "/storage/san", "roles", "PVEDatastoreAdmin", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"wide role among narrow ones", "PUT", "/access/acl", v("path", "/storage/san", "roles", "kurnik-x7k2p-space,PVEDatastoreAdmin", "tokens", "kurnik-x7k2p-team-a@pve!csi"), false},
		{"space on own bootstrap storage", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-team-a-bs", "roles", "kurnik-x7k2p-space", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"VM admin on controller VMID", "PUT", "/access/acl", v("path", "/vms/104990", "roles", "PVEVMAdmin", "tokens", "kurnik-x7k2p-team-a@pve!csi"), false},
		{"SDN admin on own vnet", "PUT", "/access/acl", v("path", "/sdn/zones/tenants/kx7k0001", "roles", "PVESDNAdmin", "users", "kurnik-x7k2p-team-a@pve"), false},
		{"SDN user on listed bridge", "PUT", "/access/acl", v("path", "/sdn/zones/localnetwork/vmbr0", "roles", "PVESDNUser", "users", "kurnik-x7k2p-team-a@pve"), true},
		{"pool of another tenant", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-b", "roles", "PVEVMAdmin", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"shared bootstrap storage the tenant holds", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-bs-1", "roles", "PVEDatastoreAdmin", "users", "kurnik-x7k2p-team-a_capmox@pve"), true},
		{"shared bootstrap storage another tenant holds", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-bs-1", "roles", "PVEDatastoreAdmin", "users", "kurnik-x7k2p-team-b_capmox@pve"), false},
		{"shared bootstrap storage nobody holds", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-bs-2", "roles", "PVEDatastoreAdmin", "users", "kurnik-x7k2p-team-a_capmox@pve"), false},
		{"wider role on a shared bootstrap storage", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-bs-1", "roles", "Administrator", "users", "kurnik-x7k2p-team-a_capmox@pve"), false},
		{"any file on a shared bootstrap storage", "DELETE", "/nodes/pve1/storage/kurnik-x7k2p-bs-2/content/kurnik-x7k2p-bs-2:iso/evil.iso", nil, true},
		{"copying any file of a shared bootstrap storage", "POST", "/nodes/pve1/storage/kurnik-x7k2p-bs-2/content/kurnik-x7k2p-bs-2:iso/evil.iso", v("target", "local"), false},
		{"taking another tenant's grant off a shared bootstrap storage", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-bs-1", "roles", "PVEDatastoreAdmin", "delete", "1", "users", "someone@pve"), true},
		{"a file of another storage through a bootstrap storage", "DELETE", "/nodes/pve1/storage/kurnik-x7k2p-bs-2/content/local:iso/evil.iso", nil, false},
		{"bootstrap storage of another tenant", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-team-b-bs", "roles", "PVEDatastoreAdmin", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"own bootstrap storage", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-team-a-bs", "roles", "PVEDatastoreAdmin", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), true},
		{"datastore admin on own storage that is no bootstrap storage", "PUT", "/access/acl", v("path", "/storage/kurnik-x7k2p-team-a", "roles", "PVEDatastoreAdmin", "users", "kurnik-x7k2p-team-a@pve"), false},
		{"repeated roles", "PUT", "/access/acl", url.Values{"path": {"/storage/san"}, "roles": {"kurnik-x7k2p-space", "Administrator"}, "tokens": {"kurnik-x7k2p-team-a@pve!csi"}}, false},
		{"repeated paths", "PUT", "/access/acl", url.Values{"path": {"/storage/san", "/"}, "roles": {"kurnik-x7k2p-space"}, "tokens": {"kurnik-x7k2p-team-a@pve!csi"}}, false},
		{"storage path with a trailing part", "PUT", "/access/acl", v("path", "/storage/san/x", "roles", "kurnik-x7k2p-space", "tokens", "kurnik-x7k2p-team-a@pve!csi"), false},
		{"ACL without role", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-a", "tokens", "kurnik-x7k2p-team-a@pve!capmox"), false},
		{"ACL for foreign subject", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-a", "roles", "PVEVMAdmin", "users", "svc-x@pve"), false},
		{"ACL on foreign pool", "PUT", "/access/acl", v("path", "/pool/dev", "roles", "PVEVMAdmin", "users", "kurnik-x7k2p-team-a@pve"), false},
		{"admin on root", "PUT", "/access/acl", v("path", "/", "roles", "Administrator", "users", "kurnik-x7k2p-team-a@pve"), false},
		{"audit on root", "PUT", "/access/acl", v("path", "/", "roles", "kurnik-x7k2p-audit", "users", "kurnik-x7k2p-team-a@pve"), true},
		{"revoke on storage no longer listed", "PUT", "/access/acl", v("path", "/storage/old", "roles", "kurnik-x7k2p-space", "delete", "1", "tokens", "kurnik-x7k2p-team-a@pve!csi"), true},
		{"mixed delete flags", "PUT", "/access/acl", url.Values{"path": {"/storage/old"}, "roles": {"kurnik-x7k2p-space"}, "delete": {"1", "0"}, "tokens": {"kurnik-x7k2p-team-a@pve!csi"}}, false},
		{"revoke from foreign subject", "PUT", "/access/acl", v("path", "/storage/old", "roles", "kurnik-x7k2p-space", "delete", "1", "users", "svc-x@pve"), false},
		{"revoke audit on root", "PUT", "/access/acl", v("path", "/", "roles", "kurnik-x7k2p-audit", "delete", "1", "tokens", "kurnik-x7k2p-team-a@pve!csi"), true},
		{"ACL on own controller VMID", "PUT", "/access/acl", v("path", "/vms/104990", "roles", "kurnik-x7k2p-csi-vm", "tokens", "kurnik-x7k2p-team-a@pve!csi"), true},
		{"ACL on foreign VMID", "PUT", "/access/acl", v("path", "/vms/4000", "roles", "kurnik-x7k2p-csi-vm", "tokens", "kurnik-x7k2p-team-a@pve!csi"), false},
		{"ACL on all VMs", "PUT", "/access/acl", v("path", "/vms", "roles", "kurnik-x7k2p-csi-vm", "tokens", "kurnik-x7k2p-team-a@pve!csi"), false},
		{"ACL on template pool", "PUT", "/access/acl", v("path", "/pool/kurnik-templates", "roles", "PVETemplateUser", "users", "kurnik-x7k2p-team-a@pve"), true},
		{"ACL on listed storage", "PUT", "/access/acl", v("path", "/storage/san", "roles", "kurnik-x7k2p-space", "users", "kurnik-x7k2p-team-a@pve"), true},
		{"ACL on unlisted storage", "PUT", "/access/acl", v("path", "/storage/local", "roles", "PVEDatastoreAdmin", "users", "kurnik-x7k2p-team-a@pve"), false},
		{"ACL on own vnet", "PUT", "/access/acl", v("path", "/sdn/zones/tenants/kx7k0001", "roles", "PVESDNUser", "users", "kurnik-x7k2p-team-a@pve"), true},
		{"ACL on foreign vnet", "PUT", "/access/acl", v("path", "/sdn/zones/zdev/dev", "roles", "PVESDNUser", "users", "kurnik-x7k2p-team-a@pve"), false},
		{"ACL without subject", "PUT", "/access/acl", v("path", "/pool/kurnik-x7k2p-team-a", "roles", "PVEVMAdmin"), false},
		{"own storage entry", "POST", "/storage", v("storage", "kurnik-x7k2p-team-a-bootstrap"), true},
		{"foreign storage entry", "DELETE", "/storage/local", nil, false},
		{"own vnet", "POST", "/cluster/sdn/vnets", v("vnet", "kx7k0001", "zone", "tenants"), true},
		{"own vnet in other zone", "POST", "/cluster/sdn/vnets", v("vnet", "kx7k0001", "zone", "zdev"), false},
		{"foreign vnet", "DELETE", "/cluster/sdn/vnets/dev", nil, false},
		{"own subnet", "POST", "/cluster/sdn/vnets/kx7k0001/subnets", v("subnet", "198.51.100.0/24"), true},
		{"apply SDN", "PUT", "/cluster/sdn", nil, true},
		{"foreign zone", "PUT", "/cluster/sdn/zones/zdev", nil, false},
		{"VM in range", "DELETE", "/nodes/pve1/qemu/104001", nil, true},
		{"VM out of range", "DELETE", "/nodes/pve1/qemu/2001", nil, false},
		{"clone into foreign range", "POST", "/nodes/pve1/qemu/104001/clone", v("newid", "9000"), false},
		{"own volume", "DELETE", "/nodes/pve1/storage/san/content/san:vm-104999-pvc-1", nil, true},
		{"foreign volume", "DELETE", "/nodes/pve1/storage/san/content/san:vm-2001-disk-0", nil, false},
		{"own VMID on a storage outside the environment", "DELETE", "/nodes/pve1/storage/other/content/other:vm-104999-pvc-1", nil, false},
		{"own VMID with dot-dot in the path", "DELETE", "/nodes/pve1/storage/san/content/san:vm-104999-pvc-1/../vm-2001-disk-0", nil, false},
		{"own bootstrap ISO", "DELETE", "/nodes/pve1/storage/kurnik-x7k2p-team-a-bootstrap/content/kurnik-x7k2p-team-a-bootstrap:iso/user-data-104001.iso", nil, true},
		{"foreign snippet", "DELETE", "/nodes/pve1/storage/local/content/local:snippets/vendor.yaml", nil, false},
		{"node config", "PUT", "/nodes/pve1/config", nil, false},
		{"cluster options", "PUT", "/cluster/options", nil, false},
	}
	for _, c := range cases {
		err := g.Check(c.method, c.path, c.params)
		if (err == nil) != c.allow {
			t.Errorf("%s: %s %s %v: allowed=%v, want %v (%v)", c.name, c.method, c.path, c.params, err == nil, c.allow, err)
		}
	}
}

// Every grant of a tenant plan passes the guard: the guard's allow-list of
// roles per path kind and the plan (contract "Proxmox privileges per
// component", section 3) do not drift apart.
func TestGuardAllowsTenantPlan(t *testing.T) {
	g := testGuard()
	for i, bridge := range []string{"", "localnetwork/vmbr0"} {
		p := TenantPlan{Prefix: g.Prefix, Tenant: "team-a", TemplatePool: g.TemplatePool,
			Storage: g.SharedStorage, ControllerVMIDs: []int{104990, 104991}, Zone: g.Zone,
			VnetPrefix: g.VnetPrefix, ExistingBridge: bridge, FlatPool: i == 1}
		for comp, list := range p.acls() {
			for _, a := range list {
				params := v("path", a.path, "roles", a.role, "tokens", p.User()+"!"+comp)
				if err := g.Check("PUT", "/access/acl", params); err != nil {
					t.Errorf("%s: grant %s on %s refused: %v", comp, a.role, a.path, err)
				}
			}
		}
	}
}

// A shared name that also carries the installation prefix keeps its shared
// meaning: no tenant role is grantable on it.
func TestGuardSharedNamesWithPrefix(t *testing.T) {
	g := testGuard()
	g.TemplatePool = "kurnik-x7k2p-templates"
	g.SharedStorage = []string{"kurnik-x7k2p-san-bs"}
	refused := []url.Values{
		v("path", "/pool/kurnik-x7k2p-templates", "roles", "PVEVMAdmin", "users", "kurnik-x7k2p-templates@pve"),
		v("path", "/storage/kurnik-x7k2p-san-bs", "roles", "PVEDatastoreAdmin", "users", "kurnik-x7k2p-san@pve"),
	}
	for _, p := range refused {
		if err := g.Check("PUT", "/access/acl", p); err == nil {
			t.Errorf("%v: allowed, want refused", p)
		}
	}
}

func TestGuardWithoutConfigRefusesEverything(t *testing.T) {
	g := &Guard{}
	for _, p := range []string{"/pools", "/access/users", "/storage", "/cluster/sdn/vnets"} {
		if g.Check("POST", p, v("poolid", "kurnik-", "userid", "kurnik-@pve", "storage", "kurnik-", "vnet", "k")) == nil {
			t.Errorf("empty guard allowed POST %s", p)
		}
	}
}

func TestGuardTemplate(t *testing.T) {
	g := &Guard{Prefix: "kurnik-image-7001-", VMIDMin: 1, VMIDMax: 0, TemplateVMID: 7001,
		TemplatePool: "kurnik-templates", SharedStorage: []string{"import"}}
	up := "/nodes/pve1/storage/import/upload"
	own := "/nodes/pve1/storage/import/content/" + url.PathEscape("import:import/kurnik-image-7001-kube-v1.qcow2")
	cases := []struct {
		name, method, path string
		params             url.Values
		allow              bool
	}{
		{"create the template", "POST", "/nodes/pve1/qemu", v("vmid", "7001", "pool", "kurnik-templates"), true},
		{"template elsewhere", "POST", "/nodes/pve1/qemu", v("vmid", "7001", "pool", "dev"), false},
		{"template in no pool", "POST", "/nodes/pve1/qemu", v("vmid", "7001"), false},
		{"restore over a VM", "POST", "/nodes/pve1/qemu",
			v("vmid", "7001", "pool", "kurnik-templates", "archive", "x", "force", "1"), false},
		{"another VMID", "POST", "/nodes/pve1/qemu", v("vmid", "7002", "pool", "kurnik-templates"), false},
		{"make it a template", "POST", "/nodes/pve1/qemu/7001/template", nil, true},
		{"tag it", "PUT", "/nodes/pve1/qemu/7001/config", v("tags", "a;b"), true},
		{"close its firewall", "PUT", "/nodes/pve1/qemu/7001/firewall/options", v("enable", "1", "policy_in", "DROP"), true},
		{"open its firewall", "PUT", "/nodes/pve1/qemu/7001/firewall/options", v("enable", "0", "policy_in", "DROP"), false},
		{"accept inbound", "PUT", "/nodes/pve1/qemu/7001/firewall/options", v("enable", "1", "policy_in", "ACCEPT"), false},
		{"change its network", "PUT", "/nodes/pve1/qemu/7001/config", v("net0", "virtio,bridge=vmbr9"), false},
		{"tags and more", "PUT", "/nodes/pve1/qemu/7001/config", v("tags", "a", "net0", "x"), false},
		{"delete the VM", "DELETE", "/nodes/pve1/qemu/7001", v("purge", "1"), false},
		{"stop the VM", "POST", "/nodes/pve1/qemu/7001/status/stop", nil, false},
		{"migrate the VM", "POST", "/nodes/pve1/qemu/7001/migrate", v("target", "pve2"), false},
		{"clone the template", "POST", "/nodes/pve1/qemu/7001/clone", v("newid", "4000"), false},
		{"create the template pool", "POST", "/pools", v("poolid", "kurnik-templates"), true},
		{"create another pool", "POST", "/pools", v("poolid", "kurnik-image-7001-x"), false},
		{"delete the template pool", "DELETE", "/pools/kurnik-templates", nil, false},
		{"create a prefixed user", "POST", "/access/users", v("userid", "kurnik-image-7001-x@pve"), false},
		{"create a prefixed storage", "POST", "/storage", v("storage", "kurnik-image-7001-x"), false},
		{"grant an ACL", "PUT", "/access/acl", v("path", "/", "users", "kurnik-image-7001-x@pve", "roles", "x"), false},
		{"upload the image", "POST", up, v("filename", "kurnik-image-7001-kube-v1.qcow2", "content", "import"), true},
		{"upload a snippet", "POST", up, v("filename", "kurnik-image-7001-x.yaml", "content", "snippets"), false},
		{"upload a foreign name", "POST", up, v("filename", "dev.qcow2", "content", "import"), false},
		{"upload another run's name", "POST", up, v("filename", "kurnik-image-7002-x.qcow2", "content", "import"), false},
		{"upload elsewhere", "POST", "/nodes/pve1/storage/local/upload",
			v("filename", "kurnik-image-7001-x.qcow2", "content", "import"), false},
		{"delete the upload", "DELETE", own, nil, true},
		{"delete a foreign file", "DELETE", "/nodes/pve1/storage/import/content/import:import/dev.qcow2", nil, false},
		{"delete another run's upload", "DELETE",
			"/nodes/pve1/storage/import/content/" + url.PathEscape("import:import/kurnik-image-7002-x.qcow2"), nil, false},
	}
	for _, c := range cases {
		if err := g.Check(c.method, c.path, c.params); (err == nil) != c.allow {
			t.Errorf("%s: allow=%v, err=%v", c.name, c.allow, err)
		}
	}
	// The operator's guard has no template VMID: none of this passes.
	op := testGuard()
	for _, c := range cases[:1] {
		if op.Check(c.method, c.path, v("vmid", "7001", "pool", "kurnik-templates")) == nil {
			t.Errorf("operator guard allowed %s", c.name)
		}
	}
	if op.Check("POST", "/pools", v("poolid", "kurnik-templates")) == nil {
		t.Error("operator guard allowed creating the template pool")
	}
}

func TestGuardFirewall(t *testing.T) {
	g := testGuard()
	cases := []struct {
		name, method, path string
		params             url.Values
		allow              bool
	}{
		{"create own ipset", "POST", "/cluster/firewall/ipset", v("name", "kurnik-x7k2p-tenants"), true},
		{"create foreign ipset", "POST", "/cluster/firewall/ipset", v("name", "dev-app"), false},
		{"add to own ipset", "POST", "/cluster/firewall/ipset/kurnik-x7k2p-a", v("cidr", "192.0.2.0/24"), true},
		{"remove from own ipset", "DELETE", "/cluster/firewall/ipset/kurnik-x7k2p-a/192.0.2.0%2F24", nil, true},
		{"add to foreign ipset", "POST", "/cluster/firewall/ipset/dev-app", v("cidr", "192.0.2.0/24"), false},
		{"delete foreign ipset", "DELETE", "/cluster/firewall/ipset/dev-app", v("force", "1"), false},
		{"create own group", "POST", "/cluster/firewall/groups", v("group", "kurnik-x7k2p-abcde"), true},
		{"create foreign group", "POST", "/cluster/firewall/groups", v("group", "dev"), false},
		{"own rule", "POST", "/cluster/firewall/groups/kurnik-x7k2p-abcde",
			v("type", "in", "action", "DROP", "source", "+kurnik-x7k2p-tenants"), true},
		{"rule on a foreign ipset", "POST", "/cluster/firewall/groups/kurnik-x7k2p-abcde",
			v("type", "in", "action", "ACCEPT", "source", "+dc/dev-app"), false},
		{"rule in a foreign group", "POST", "/cluster/firewall/groups/dev", v("type", "in", "action", "ACCEPT"), false},
		{"delete a foreign group rule", "DELETE", "/cluster/firewall/groups/dev/0", nil, false},
		{"own VM uses own group", "POST", "/nodes/pve1/qemu/104001/firewall/rules",
			v("type", "group", "action", "kurnik-x7k2p-abcde"), true},
		{"own VM uses a foreign group", "POST", "/nodes/pve1/qemu/104001/firewall/rules",
			v("type", "group", "action", "dev"), false},
		{"rename a foreign group to own", "POST", "/cluster/firewall/groups", v("group", "kurnik-x7k2p-abcde", "rename", "dev"), false},
		{"rename a foreign ipset to own", "POST", "/cluster/firewall/ipset", v("name", "kurnik-x7k2p-a", "rename", "dev-app"), false},
		{"rename own group", "POST", "/cluster/firewall/groups", v("group", "kurnik-x7k2p-b", "rename", "kurnik-x7k2p-a"), true},
		{"change a VM rule to a foreign group", "PUT", "/nodes/pve1/qemu/104001/firewall/rules/0", v("action", "dev"), false},
		{"rule on a foreign alias", "POST", "/nodes/pve1/qemu/104001/firewall/rules", v("type", "in", "action", "ACCEPT", "source", "dev-net"), false},
		{"rule on an address", "POST", "/nodes/pve1/qemu/104001/firewall/rules", v("type", "in", "action", "DROP", "source", "192.0.2.0/24"), true},
		{"own VM ipfilter set", "POST", "/nodes/pve1/qemu/104001/firewall/ipset", v("name", "ipfilter-net0"), true},
		{"own VM options", "PUT", "/nodes/pve1/qemu/104001/firewall/options", v("enable", "1"), true},
		{"foreign VM options", "PUT", "/nodes/pve1/qemu/2001/firewall/options", v("enable", "0"), false},
		{"datacenter options", "PUT", "/cluster/firewall/options", v("enable", "0"), false},
		{"node options", "PUT", "/nodes/pve1/firewall/options", v("enable", "0"), false},
	}
	for _, c := range cases {
		if err := g.Check(c.method, c.path, c.params); (err == nil) != c.allow {
			t.Errorf("%s: allow=%v, err=%v", c.name, c.allow, err)
		}
	}
}

func TestGuardAppliance(t *testing.T) {
	g := &Guard{ApplianceVMID: 7050}
	cases := []struct {
		name, method, path string
		params             url.Values
		allow              bool
	}{
		{"tag and note", "PUT", "/nodes/pve1/qemu/7050/config", v("tags", "kurnik-appliance", "description", "x"), true},
		{"note only", "PUT", "/nodes/pve1/qemu/7050/config", v("description", "x"), true},
		{"another VM", "PUT", "/nodes/pve1/qemu/7051/config", v("tags", "a"), false},
		{"network", "PUT", "/nodes/pve1/qemu/7050/config", v("tags", "a", "net0", "x"), false},
		{"nothing", "PUT", "/nodes/pve1/qemu/7050/config", nil, false},
		{"stop", "POST", "/nodes/pve1/qemu/7050/status/stop", nil, false},
		{"delete", "DELETE", "/nodes/pve1/qemu/7050", nil, false},
		{"a pool", "POST", "/pools", v("poolid", "kurnik-x"), false},
	}
	for _, c := range cases {
		if err := g.Check(c.method, c.path, c.params); (err == nil) != c.allow {
			t.Errorf("%s: allow=%v, got %v", c.name, c.allow, err)
		}
	}
}
