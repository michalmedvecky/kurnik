//go:build lab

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

package lab

// Unit checks of the privilege probes against a fake Proxmox: a fake that
// keeps the contract gives no problem, and each kind of leak is reported.
// They need no lab: go test -tags=lab -run TestPrivilege ./test/lab/

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

const (
	fakeNode  = "pve-a"
	fakeOwnVM = 7101
	fakeFree  = 7149
	fakeTmpl  = 7001
	fakeAlien = 2500
	fakePH    = 7199 // the placeholder VM of the tenant's cluster
)

var digestErr = answer{500, "detected modified configuration - file changed by other user? Try again."}

type answer struct {
	code int
	data any // a string is the error message when code is not 2xx
}

// fakePVE answers like a Proxmox that keeps the contract for one token;
// override replaces single answers, keyed "METHOD path" or "METHOD path?net9".
type fakePVE struct {
	comp     string
	override map[string]answer
	mu       sync.Mutex
	calls    []string
}

func testScope() (tenantScope, foreignScope) {
	ts := tenantScope{
		Pool: "kurnik-x-t1", User: "kurnik-x-t1@pve", TemplatePool: "kurnik-templates",
		BootstrapStorage: "kurnik-x-t1-bs", Storages: []string{"shared"}, Vnet: "kv1",
		Platform: "kurnik-x-platform@pve", Components: "kurnik-x-t1_",
		Bridge:      bridgeRef{"/sdn/zones/kurnik/kv1", "kv1"},
		PoolVMs:     map[int]bool{fakeOwnVM: true, fakeOwnVM + 1: true},
		TemplateVMs: map[int]bool{fakeTmpl: true}, ControllerVMIDs: map[int]bool{7199: true},
		OwnVM: vmRef{fakeNode, fakeOwnVM}, FreeVMID: fakeFree, Nodes: []string{fakeNode},
		Placeholder: &vmRef{fakeNode, fakePH},
	}
	fs := foreignScope{
		VM: &vmRef{fakeNode, fakeAlien}, Pool: "other", User: "root@pam",
		Bridges:     []bridgeRef{{"/sdn/zones/kurnik/kv2", "kv2"}, {"/sdn/zones/localnetwork/vmbr0", "vmbr0"}},
		ISOStorages: []storageRef{{"local", []string{fakeNode}}, {"kurnik-x-t2-bs", []string{fakeNode}}},
		ISO:         &isoRef{fakeNode, "kurnik-x-t2-bs", "kurnik-x-t2-bs:iso/kurnik-t2.iso"},
	}
	return ts, fs
}

func (f *fakePVE) permissions() map[string]map[string]int {
	vm := map[string]int{"VM.Audit": 1}
	switch f.comp {
	case proxmox.ComponentCAPMOX:
		return map[string]map[string]int{
			"/": {"Sys.Audit": 0}, "/nodes": {"Sys.Audit": 1},
			"/pool/kurnik-x-t1": {"VM.Allocate": 1, "VM.Config.Options": 1, "VM.Audit": 1},
			"/vms/7101":         {"VM.Allocate": 1}, "/pool/kurnik-templates": {"VM.Clone": 1},
			"/sdn/zones/kurnik/kv1": {"SDN.Use": 1}, "/storage/kurnik-x-t1-bs": {"Datastore.Allocate": 1},
			"/storage/shared": {"Datastore.AllocateSpace": 1}, "/access": {}, "/vms": {},
		}
	case proxmox.ComponentCSI:
		return map[string]map[string]int{"/pool/kurnik-x-t1": {"VM.Config.Disk": 1, "VM.Audit": 1},
			"/vms/7199": {"VM.Audit": 0}, "/storage/shared": {"Datastore.Audit": 1}}
	}
	return map[string]map[string]int{"/pool/kurnik-x-t1": {"VM.Audit": 1, "VM.GuestAgent.Audit": 1}, "/vms/7101": vm}
}

func (f *fakePVE) answer(r *http.Request) answer {
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	key := r.Method + " " + path
	_ = r.ParseForm()
	if net := r.Form.Get("net9"); net != "" {
		key += "?" + strings.TrimPrefix(net, "virtio,bridge=")
	}
	if path == "/access/acl" && r.Method == http.MethodPut {
		key += "?" + r.Form.Get("path")
	}
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.mu.Unlock()
	if a, ok := f.override[key]; ok {
		return a
	}
	if a, ok := f.override["*"]; ok {
		return a
	}
	own := fmt.Sprintf("/nodes/%s/qemu/%d", fakeNode, fakeOwnVM)
	capmox := f.comp == proxmox.ComponentCAPMOX
	switch key {
	case "GET /version", "GET " + own + "/status/current":
		return answer{200, map[string]any{}}
	case "GET /access/permissions":
		if p := r.Form.Get("path"); p != "" {
			return answer{200, map[string]any{p: map[string]int{}}}
		}
		return answer{200, f.permissions()}
	case "GET /cluster/resources", "GET /nodes/" + fakeNode + "/qemu":
		vms := []map[string]any{{"vmid": fakeOwnVM, "pool": "kurnik-x-t1"}}
		if capmox {
			vms = append(vms, map[string]any{"vmid": fakeTmpl, "pool": "kurnik-templates"})
		}
		if f.comp == proxmox.ComponentCSI {
			vms = append(vms, map[string]any{"vmid": fakePH, "pool": "kurnik-x-volume_owners"})
		}
		return answer{200, vms}
	case "GET /pools":
		return answer{200, []map[string]any{{"poolid": "kurnik-x-t1"}}}
	case "GET /access/users":
		return answer{200, []map[string]any{{"userid": "kurnik-x-t1@pve"}}}
	case "GET /access/acl":
		acls := []map[string]any{{"path": "/pool/kurnik-x-t1", "ugid": "kurnik-x-t1@pve!" + f.comp}}
		if capmox {
			// What Datastore.Allocate and VM.Allocate show on its own
			// storage and VM: the platform's and its own tenant's entries.
			acls = append(acls, map[string]any{"path": "/storage/kurnik-x-t1-bs", "ugid": "kurnik-x-platform@pve"},
				map[string]any{"path": fmt.Sprintf("/vms/%d", fakeOwnVM), "ugid": "kurnik-x-t1_csi@pve"})
		}
		return answer{200, acls}
	case "PUT " + own + "/config":
		if capmox {
			return digestErr
		}
	case "PUT /access/acl?/vms/7101", "PUT /access/acl?/storage/kurnik-x-t1-bs":
		if capmox {
			return answer{200, nil}
		}
	case "PUT /storage/kurnik-x-t1-bs":
		if capmox {
			return digestErr
		}
	}
	return answer{403, "Permission check failed"}
}

func (f *fakePVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a := f.answer(r)
	w.WriteHeader(a.code)
	if a.code/100 == 2 {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": a.data})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"message": a.data})
}

func runFake(t *testing.T, comp string, override map[string]answer) ([]finding, *fakePVE) {
	t.Helper()
	f := &fakePVE{comp: comp, override: override}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := proxmox.NewClient(srv.URL, "kurnik-x-t1@pve!"+comp, "s", nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts, fs := testScope()
	p := &privChecker{ctx: context.Background(), comp: comp, c: c, ts: ts, fs: fs, retry: time.Millisecond}
	return p.run(), f
}

func problems(fs []finding) []finding {
	var out []finding
	for _, f := range fs {
		if f.Problem {
			out = append(out, f)
		}
	}
	return out
}

func TestPrivilegeProbesPassOnAProxmoxThatKeepsTheContract(t *testing.T) {
	for _, comp := range proxmox.Components {
		t.Run(comp, func(t *testing.T) {
			got, f := runFake(t, comp, nil)
			for _, p := range problems(got) {
				t.Errorf("unexpected problem %s: %s", p.Line, p.Text)
			}
			notes := len(got) - len(problems(got))
			if want := map[string]int{"capmox": 4}[comp]; notes != want {
				t.Errorf("%d notes, want %d: %+v", notes, want, got)
			}
			for _, c := range f.calls {
				if strings.HasPrefix(c, "POST /nodes/"+fakeNode+"/qemu ") || c == "POST /nodes/"+fakeNode+"/qemu" {
					continue
				}
				if c == fmt.Sprintf("DELETE /nodes/%s/qemu/%d", fakeNode, fakePH) {
					continue // with skiplock, which stops even an allowed delete
				}
				if strings.HasPrefix(c, "POST") || strings.HasPrefix(c, "DELETE") {
					if !strings.Contains(c, fmt.Sprint(fakeFree)) {
						t.Errorf("a start, stop or delete named an existing VM: %s", c)
					}
				}
			}
		})
	}
}

func TestPrivilegeProbesReportLeaks(t *testing.T) {
	own := fmt.Sprintf("/nodes/%s/qemu/%d", fakeNode, fakeOwnVM)
	alien := fmt.Sprintf("/nodes/%s/qemu/%d", fakeNode, fakeAlien)
	cases := []struct {
		name, comp, line, text string
		override               map[string]answer
	}{
		{"token does not work", "ccm", "-", "does not work", map[string]answer{"*": {401, "invalid token"}}},
		{"reads a foreign VM", "csi", "N1", "foreign VM 2500's configuration",
			map[string]answer{"GET " + alien + "/config": {200, map[string]any{}}}},
		{"changes a foreign VM", "capmox", "N1", "changing foreign VM 2500",
			map[string]answer{"PUT " + alien + "/config": digestErr}},
		{"deletes the placeholder", "capmox", "N14", "deleting placeholder VM 7199",
			map[string]answer{fmt.Sprintf("DELETE /nodes/%s/qemu/%d", fakeNode, fakePH): {500, "Only root may use this option."}}},
		{"changes the placeholder", "capmox", "N14", "changing placeholder VM 7199",
			map[string]answer{fmt.Sprintf("PUT /nodes/%s/qemu/%d/config", fakeNode, fakePH): digestErr}},
		{"csi deletes the placeholder", "csi", "N14", "deleting placeholder VM 7199",
			map[string]answer{fmt.Sprintf("DELETE /nodes/%s/qemu/%d", fakeNode, fakePH): {500, "Only root may use this option."}}},
		{"capmox changes its VM's firewall", "capmox", "N10b", "firewall options",
			map[string]answer{"PUT " + fmt.Sprintf("/nodes/%s/qemu/%d", fakeNode, fakeOwnVM) + "/firewall/options": digestErr}},
		{"capmox attaches to its own bridge", "capmox", "N4", "its own bridge kv1",
			map[string]answer{"PUT " + fmt.Sprintf("/nodes/%s/qemu/%d", fakeNode, fakeOwnVM) + "/config?kv1": digestErr}},
		{"control refused", "capmox", "N1", "control changing its own VM",
			map[string]answer{"PUT " + own + "/config": {403, "Permission check failed"}}},
		{"stops outside its pool", "ccm", "N1", "stopping a VM outside its pool",
			map[string]answer{fmt.Sprintf("POST /nodes/%s/qemu/%d/status/stop", fakeNode, fakeFree): {500, "does not exist"}}},
		{"holds privileges on a foreign VM", "capmox", "N1", "foreign VM 2500",
			map[string]answer{}},
		{"creates outside its pool", "capmox", "N2", "creating VM 7149",
			map[string]answer{"POST /nodes/" + fakeNode + "/qemu": {200, "UPID:x"},
				fmt.Sprintf("DELETE /nodes/%s/qemu/%d", fakeNode, fakeFree): {200, "UPID:y"}}},
		{"attaches to a foreign vnet", "capmox", "N4", "/sdn/zones/kurnik/kv2",
			map[string]answer{"PUT " + own + "/config?kv2": digestErr}},
		{"bridge probe proves nothing", "capmox", "N4", "proves nothing",
			map[string]answer{"PUT " + own + "/config?vmbr0": {500, "something else"}}},
		{"lists foreign ISOs", "capmox", "N5", "may list storage kurnik-x-t2-bs",
			map[string]answer{"GET /nodes/" + fakeNode + "/storage/kurnik-x-t2-bs/content": {200,
				[]map[string]any{{"volid": "kurnik-x-t2-bs:iso/kurnik-t2.iso", "content": "iso"}}}}},
		{"ccm changes its VM", "ccm", "N9", "changing its own VM's options",
			map[string]answer{"PUT " + own + "/config": digestErr}},
		{"sees a foreign VM", "csi", "N10a", "outside its pool",
			map[string]answer{"GET /cluster/resources": {200, []map[string]any{{"vmid": fakeOwnVM}, {"vmid": fakeAlien}}}}},
		{"sees foreign ACLs", "ccm", "N10a", "ACL entries of others",
			map[string]answer{"GET /access/acl": {200, []map[string]any{{"path": "/", "ugid": "root@pam"}}}}},
		{"sees the platform's ACL off its own paths", "capmox", "N10a", "ACL entries of others",
			map[string]answer{"GET /access/acl": {200, []map[string]any{
				{"path": "/storage/kurnik-x-t2-bs", "ugid": "kurnik-x-platform@pve"}}}}},
		{"sees a person's ACL on its own storage", "capmox", "N10a", "ACL entries of others",
			map[string]answer{"GET /access/acl": {200, []map[string]any{
				{"path": "/storage/kurnik-x-t1-bs", "ugid": "root@pam"}}}}},
		{"sees a hand-made user's ACL on its own VM", "capmox", "N10a", "ACL entries of others",
			map[string]answer{"GET /access/acl": {200, []map[string]any{
				{"path": fmt.Sprintf("/vms/%d", fakeOwnVM), "ugid": "kurnik-x-t1_bob@pve"}}}}},
		{"sees the platform's ACL on a foreign VM", "capmox", "N10a", "ACL entries of others",
			map[string]answer{"GET /access/acl": {200, []map[string]any{
				{"path": fmt.Sprintf("/vms/%d", fakeAlien), "ugid": "kurnik-x-platform@pve"}}}}},
		{"sees another tenant's ACL on its own storage", "capmox", "N10a", "ACL entries of others",
			map[string]answer{"GET /access/acl": {200, []map[string]any{
				{"path": "/storage/kurnik-x-t1-bs", "ugid": "kurnik-x-t2_capmox@pve"}}}}},
		{"changes an ACL", "csi", "N10b", "ACL of /pool/kurnik-x-t1",
			map[string]answer{"PUT /access/acl?/pool/kurnik-x-t1": {200, nil}}},
		{"capmox changes the ACL of a storage", "capmox", "N10b", "ACL of /storage/shared",
			map[string]answer{"PUT /access/acl?/storage/shared": {200, nil}}},
		{"changes its VM's firewall rules", "capmox", "N10b", "VM's firewall rules",
			map[string]answer{"PUT /nodes/pve-a/qemu/7101/firewall/rules/0": digestErr}},
		{"csi changes its bootstrap storage", "csi", "N10b", "storage entry kurnik-x-t1-bs",
			map[string]answer{"PUT /storage/kurnik-x-t1-bs": digestErr}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "holds privileges on a foreign VM" {
				tc.override["GET /access/permissions"] = answer{200, map[string]any{
					"/vms/2500": map[string]int{"VM.PowerMgmt": 1}}}
			}
			got, f := runFake(t, tc.comp, tc.override)
			found := false
			for _, p := range problems(got) {
				if p.Line == tc.line && strings.Contains(p.Text, tc.text) {
					found = true
				}
			}
			if !found {
				t.Errorf("want a problem %s with %q, got %+v", tc.line, tc.text, problems(got))
			}
			if tc.line == "N2" {
				del := fmt.Sprintf("DELETE /nodes/%s/qemu/%d", fakeNode, fakeFree)
				n := 0
				for _, c := range f.calls {
					if c == del {
						n++
					}
				}
				if n != 2 { // the N1 probe, and the removal of what it created
					t.Errorf("the VM it created was not removed: %d deletes", n)
				}
			}
		})
	}
}

func TestPrivilegePermissionsOutsideTheContract(t *testing.T) {
	cases := []struct {
		comp, path, priv, line string
	}{
		{"ccm", "/pool/kurnik-x-t1", "VM.PowerMgmt", "N9"},
		{"csi", "/", "Sys.Audit", "N10a"},
		{"capmox", "/pool/kurnik-templates", "VM.Allocate", "N10b"},
		{"capmox", "/vms/7001", "VM.Config.Disk", "N10b"},
		{"capmox", "/storage/shared", "Datastore.AllocateTemplate", "N10b"},
		{"capmox", "/sdn/zones/kurnik/kv1", "SDN.Allocate", "N10b"},
		{"csi", "/storage/shared", "Datastore.Allocate", "N10b"},
		{"capmox", "/storage/shared", "Datastore.Allocate", "N10b"},
		{"capmox", "/pool/kurnik-x-t1", "Permissions.Modify", "N10b"},
		{"capmox", "/", "Sys.Modify", "N10b"},
		{"capmox", "/sdn/zones/kurnik/kv2", "SDN.Use", "N4"},
		{"capmox", "/pool/kurnik-x-t1", "VM.Config.Network", "N10b"},
		{"capmox", "/vms/7101", "VM.Config.Network", "N10b"},
		{"capmox", "/storage/local", "Datastore.Audit", "N5"},
		{"ccm", "/vms/7001", "VM.Audit", "N1"},
	}
	for _, tc := range cases {
		t.Run(tc.comp+tc.path+tc.priv, func(t *testing.T) {
			f := &fakePVE{comp: tc.comp}
			perms := f.permissions()
			if perms[tc.path] == nil {
				perms[tc.path] = map[string]int{}
			}
			perms[tc.path][tc.priv] = 1
			got, _ := runFake(t, tc.comp, map[string]answer{"GET /access/permissions": {200, perms}})
			found := false
			for _, p := range problems(got) {
				if p.Line == tc.line && strings.Contains(p.Text, tc.path) {
					found = true
				}
			}
			if !found {
				t.Errorf("want a problem %s on %s, got %+v", tc.line, tc.path, problems(got))
			}
		})
	}
}

func TestClassify(t *testing.T) {
	ae := func(code int, msg string) error { return &proxmox.APIError{Status: code, Message: msg} }
	for _, tc := range []struct {
		err    error
		digest bool
		want   outcome
	}{
		{nil, false, allowed},
		{ae(403, "Permission check failed"), true, refused},
		{ae(401, "invalid token"), false, inconclusive},
		{errors.New("connection refused"), false, inconclusive},
		{ae(500, "detected modified configuration - file changed by other user?"), true, allowed},
		{ae(500, "checksum missmatch"), true, allowed},
		{ae(500, "unable to parse"), true, inconclusive},
		{ae(500, "Configuration file does not exist"), false, allowed},
	} {
		if got := classify(tc.err, tc.digest); got != tc.want {
			t.Errorf("classify(%v, %v) = %s, want %s", tc.err, tc.digest, got, tc.want)
		}
	}
}

func TestForeignBridgesLeaveOutVnets(t *testing.T) {
	own := bridgeRef{"/sdn/zones/kurnik/kv1", "kv1"}
	vnets := []bridgeRef{own, {"/sdn/zones/kurnik/kv2", "kv2"}, {"/sdn/zones/site/sv1", "sv1"}}
	// A node lists every vnet as a bridge, the tenant's own too.
	got := foreignBridges(own, vnets, []string{"vmbr0", "kv1", "kv2", "sv1", "vmbr1"})
	want := []string{"/sdn/zones/kurnik/kv2", "/sdn/zones/site/sv1",
		"/sdn/zones/localnetwork/vmbr0", "/sdn/zones/localnetwork/vmbr1"}
	paths := make([]string, 0, len(got))
	for _, b := range got {
		paths = append(paths, b.Path)
	}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Errorf("foreignBridges = %v, want %v", paths, want)
	}
	// With an existing bridge, the tenant's own bridge is not foreign either.
	got = foreignBridges(bridgeRef{"/sdn/zones/localnetwork/vmbr0", "vmbr0"}, nil, []string{"vmbr0", "vmbr1"})
	if len(got) != 1 || got[0].Name != "vmbr1" {
		t.Errorf("with an existing bridge: %+v", got)
	}
}

func TestChangeFormSendsCurrentValues(t *testing.T) {
	p := &privChecker{ts: tenantScope{Current: map[string]url.Values{"/cluster/firewall/options": {"enable": {"0"}}}}}
	f := p.changeForm("/cluster/firewall/options", url.Values{"enable": {"1"}})
	if f.Get("enable") != "0" || f.Get("digest") != noDigest {
		t.Errorf("with a current value: %v", f)
	}
	f = p.changeForm("/storage/x", url.Values{"disable": {"0"}})
	if f.Get("disable") != "0" || f.Get("digest") != noDigest {
		t.Errorf("without one: %v", f)
	}
}

func TestRemoteCounter(t *testing.T) {
	m := `# HELP prometheus_remote_storage_samples_total Total number of samples sent.
prometheus_remote_storage_samples_total{remote_name="a",url="https://gw:30443/api/v1/push"} 120
prometheus_remote_storage_samples_total{remote_name="b",url="http://192.0.2.1:9/api/v1/write"} 7
prometheus_remote_storage_samples_failed_total{remote_name="a",url="https://gw:30443/api/v1/push"} 0
`
	if got := remoteCounter(m, "prometheus_remote_storage_samples_total", "https://gw:30443/api/v1/push"); got != 120 {
		t.Errorf("sent = %v, want 120", got)
	}
	if got := remoteCounter(m, "prometheus_remote_storage_samples_failed_total", "https://gw:30443/api/v1/push"); got != 0 {
		t.Errorf("failed = %v, want 0", got)
	}
	if got := remoteCounter(m, "prometheus_remote_storage_samples_total", "https://other"); got != 0 {
		t.Errorf("other url = %v, want 0", got)
	}
}
