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

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadImageEnv(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "env.yaml")
	if err := os.WriteFile(p, []byte(`apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata: {name: lab}
spec:
  endpoint: {urls: ["https://pve1.example.com:8006/"], insecureSkipVerify: true}
  nodes: [pve1]
  templatePool: kurnik-images
  storage: [shared]
  vmidRange: {start: 7300, end: 7999}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := readImageEnv(p)
	if err != nil {
		t.Fatal(err)
	}
	if e.url != "https://pve1.example.com:8006" || !e.insecure || e.nodes[0] != "pve1" ||
		e.templatePool != "kurnik-images" || e.storage[0] != "shared" || e.vmidStart != 7300 || e.vmidEnd != 7999 {
		t.Fatalf("env = %+v", e)
	}
}

func TestRunImageValidates(t *testing.T) {
	for args, want := range map[string]string{
		"":       "usage",
		"import": "required",
		"import --environment e --token-file t --file f --vmid 7001 --kubernetes-version 1.36": "not of the form",
	} {
		err := runImage(strings.Fields(args))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
}

// fakeProxmox answers the calls image import makes and records the changes.
type fakeProxmox struct {
	vms      string // cluster/resources entries, JSON
	failTag  bool
	failWait bool
	changes  []string
	forms    map[string]url.Values
}

func (f *fakeProxmox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/api2/json")
	if r.Method != http.MethodGet {
		f.changes = append(f.changes, r.Method+" "+p)
		if f.forms == nil {
			f.forms = map[string]url.Values{}
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			_ = r.ParseForm()
			f.forms[r.Method+" "+p] = r.PostForm
		}
	}
	reply := func(code int, data string) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"data":`+data+`}`)
	}
	switch {
	case p == "/cluster/resources":
		reply(200, `[{"type":"node","node":"pve1","status":"online"}`+f.vms+`]`)
	case p == "/nodes/pve1/storage":
		reply(200, `[{"storage":"import","content":"import","active":1}]`)
	case p == "/pools/kurnik-images" && r.Method == http.MethodGet:
		w.WriteHeader(500)
		_, _ = io.WriteString(w, `{"data":null,"message":"pool 'kurnik-images' does not exist\n"}`)
	case strings.HasSuffix(p, "/status"):
		if f.failWait {
			reply(200, `{"status":"stopped","exitstatus":"upload failed"}`)
			return
		}
		reply(200, `{"status":"stopped","exitstatus":"OK"}`)
	case strings.HasSuffix(p, "/upload"), p == "/nodes/pve1/qemu":
		_, _ = io.Copy(io.Discard, r.Body)
		reply(200, `"UPID:pve1:1:1:1:x:y:z:"`)
	case strings.HasSuffix(p, "/config") && f.failTag:
		reply(500, `null`)
	default:
		reply(200, `null`)
	}
}

func imageTestOptions(t *testing.T, f *fakeProxmox) imageOptions {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	env := filepath.Join(dir, "env.yaml")
	token := filepath.Join(dir, "token")
	img := filepath.Join(dir, "image.qcow2")
	files := map[string]string{
		env: "apiVersion: kurnik.run/v1alpha1\nkind: ProxmoxEnvironment\nmetadata: {name: lab}\nspec:\n" +
			"  endpoint: {urls: [\"" + srv.URL + "\"], insecureSkipVerify: true}\n  nodes: [pve1]\n" +
			"  templatePool: kurnik-images\n  storage: [shared]\n  vmidRange: {start: 7300, end: 7999}\n",
		token: "kurnik@pve!t=secret\n",
		img:   "QFI\xfbimage",
	}
	for p, c := range files {
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	toQcow2 = func(p string) (string, func(), error) { return p, func() {}, nil }
	t.Cleanup(func() { toQcow2 = qcow2 })
	return imageOptions{environment: env, tokenFile: token, file: img, version: "v1.36.7", os: osUbuntu, vmid: 7001}
}

func TestImageImport(t *testing.T) {
	f := &fakeProxmox{}
	if err := imageTestOptions(t, f).run(t.Context()); err != nil {
		t.Fatal(err)
	}
	vol := "import:import/kurnik-image-7001-ubuntu-2404-kube-v1.36.7.qcow2" // the server sees it decoded
	want := []string{
		"POST /pools",
		"POST /nodes/pve1/storage/import/upload",
		"POST /nodes/pve1/qemu",
		"PUT /nodes/pve1/qemu/7001/config",
		"PUT /nodes/pve1/qemu/7001/firewall/options",
		"POST /nodes/pve1/qemu/7001/template",
		"DELETE /nodes/pve1/storage/import/content/" + vol,
	}
	if strings.Join(f.changes, "\n") != strings.Join(want, "\n") {
		t.Fatalf("changes:\n%s\nwant:\n%s", strings.Join(f.changes, "\n"), strings.Join(want, "\n"))
	}
}

// A Flatcar template is told from an Ubuntu one by a tag of its own, and the
// two may exist for one version.
func TestImageImportFlatcar(t *testing.T) {
	const other = `,{"type":"qemu","vmid":7002,"node":"pve1","template":1,` +
		`"tags":"kurnik-node-image;kube-v1.36.7`
	f := &fakeProxmox{vms: other + `"}`}
	o := imageTestOptions(t, f)
	o.os = osFlatcar
	if err := o.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.forms["PUT /nodes/pve1/qemu/7001/config"].Get("tags"); got != "kurnik-node-image;kube-v1.36.7;os-flatcar" {
		t.Errorf("tags %q", got)
	}
	create := f.forms["POST /nodes/pve1/qemu"]
	if create.Get("name") != "kurnik-flatcar-kube-v1.36.7" || !strings.Contains(create.Get("description"), "Flatcar") {
		t.Errorf("created %v", create)
	}
	f = &fakeProxmox{vms: other + `;os-flatcar"}`}
	o = imageTestOptions(t, f)
	o.os = osFlatcar
	if err := o.run(t.Context()); err == nil || !strings.Contains(err.Error(), "(Flatcar); delete it first") {
		t.Errorf("a second Flatcar template: %v", err)
	}
	if err := imageTestOptions(t, f).run(t.Context()); err != nil {
		t.Errorf("Ubuntu beside Flatcar: %v", err)
	}
}

func TestImageImportRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		vms, want string
		vmid      int
		node      string
	}{
		"VMID in vmidRange": {vmid: 7300, want: "inside the environment's vmidRange"},
		"VMID in use":       {vms: `,{"type":"qemu","vmid":7001,"node":"pve1"}`, want: "in use"},
		"version imported": {vms: `,{"type":"qemu","vmid":7002,"node":"pve1","template":1,` +
			`"tags":"kurnik-node-image;kube-v1.36.7"}`, want: "already the node image"},
		"foreign node": {node: "pve9", want: "not one of the environment's nodes"},
	} {
		f := &fakeProxmox{vms: c.vms}
		o := imageTestOptions(t, f)
		if c.vmid != 0 {
			o.vmid = c.vmid
		}
		o.node = c.node
		err := o.run(t.Context())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if len(f.changes) != 0 {
			t.Errorf("%s: changed %v", name, f.changes)
		}
	}
}

func TestImageImportCleansUp(t *testing.T) {
	f := &fakeProxmox{failWait: true}
	if err := imageTestOptions(t, f).run(t.Context()); err == nil {
		t.Fatal("a failed upload succeeded")
	}
	if last := f.changes[len(f.changes)-1]; !strings.HasPrefix(last, "DELETE /nodes/pve1/storage/import/content/") {
		t.Errorf("the upload was not deleted after a failure: %v", f.changes)
	}
	f = &fakeProxmox{failTag: true}
	err := imageTestOptions(t, f).run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "delete VM 7001") {
		t.Errorf("a failed tag: %v", err)
	}
	if last := f.changes[len(f.changes)-1]; !strings.HasPrefix(last, "DELETE /nodes/pve1/storage/import/content/") {
		t.Errorf("the upload was not deleted after a failure: %v", f.changes)
	}
}
