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
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestGatewayAddress(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.10":           "192.0.2.10:30443",
		"192.0.2.10:443":       "192.0.2.10:443",
		"metrics.example.org":  "metrics.example.org:30443",
		"[2001:db8::1]:8443":   "2001:db8::1:8443",
		"2001:db8::1":          "2001:db8::1:30443",
		"metrics.example.org:": "",
		"a/b":                  "",
		"192.0.2.10:99999":     "",
	} {
		h, p, err := gatewayAddress(in)
		got := ""
		if err == nil {
			got = h + ":" + itoa(p)
		}
		if got != want {
			t.Errorf("%q: %q (%v), want %q", in, got, err, want)
		}
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// testCA is a file with a certificate.
func testCA(t *testing.T) string {
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(file, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestMonitoringValidate(t *testing.T) {
	creds := filepath.Join(t.TempDir(), "s3")
	_ = os.WriteFile(creds, []byte("key:secret\n"), 0o600)
	bad := filepath.Join(t.TempDir(), "bad")
	_ = os.WriteFile(bad, []byte("key-only\n"), 0o600)
	own := func(s siteS3) monitoringOptions {
		s.endpoint, s.bucket, s.credentialsFile = "s3.example.org", "b", creds
		return monitoringOptions{enabled: true, s3: s}
	}
	for _, c := range []struct {
		o  monitoringOptions
		ok bool
	}{
		{monitoringOptions{enabled: true}, true},
		{monitoringOptions{enabled: false, address: "a/b"}, true},
		{monitoringOptions{enabled: true, address: "192.0.2.10"}, true},
		{monitoringOptions{enabled: false, s3: siteS3{bucket: "b"}}, false},
		{monitoringOptions{enabled: true, backupRecipients: bad}, false},
		{monitoringOptions{enabled: true, s3: siteS3{bucket: "b"}}, false},
		{monitoringOptions{enabled: true, s3: siteS3{endpoint: "s3.example.org", bucket: "b", credentialsFile: creds}}, true},
		{monitoringOptions{enabled: true,
			s3: siteS3{endpoint: "https://s3.example.org", bucket: "b", credentialsFile: creds}}, false},
		{monitoringOptions{enabled: true, s3: siteS3{endpoint: "s3.example.org", credentialsFile: creds}}, false},
		{monitoringOptions{enabled: true, s3: siteS3{endpoint: "s3.example.org", bucket: "b", credentialsFile: bad}}, false},
		{own(siteS3{caFile: testCA(t)}), true},
		{own(siteS3{caFile: testCA(t), insecure: true}), false},
		{own(siteS3{caFile: creds}), false},
		{own(siteS3{caFile: "missing"}), false},
		{monitoringOptions{enabled: true, s3: siteS3{caFile: testCA(t)}}, false},
	} {
		if err := c.o.validate(); (err == nil) != c.ok {
			t.Errorf("%+v: %v, want ok=%v", c.o, err, c.ok)
		}
	}
}

func TestMonitoringOverlay(t *testing.T) {
	type overlay struct {
		Resources []string `json:"resources"`
		Images    []struct {
			Name, NewName, NewTag string
		} `json:"images"`
		Patches []struct {
			Target map[string]string `json:"target"`
			Patch  string            `json:"patch"`
		} `json:"patches"`
	}
	read := func(b []byte, err error) (overlay, string) {
		if err != nil {
			t.Fatal(err)
		}
		var ov overlay
		if err := yaml.Unmarshal(b, &ov); err != nil {
			t.Fatal(err)
		}
		all := ""
		for _, p := range ov.Patches {
			all += p.Target["kind"] + "/" + p.Target["name"] + " " + p.Patch + "\n"
		}
		return ov, all
	}
	ov, all := read(monitoringOptions{enabled: true, address: "192.0.2.10"}.
		monitoringOverlay("reg.example:5000/x/op:v0.2.0", "abc"))
	if strings.Join(ov.Resources, ",") != "../config/monitoring" {
		t.Errorf("resources %v", ov.Resources)
	}
	if ov.Images[0].NewName != "reg.example:5000/x/op" || ov.Images[0].NewTag != "v0.2.0" {
		t.Errorf("images %+v", ov.Images)
	}
	if !strings.Contains(all, `"/spec/ipAddresses","value":["192.0.2.10"]`) ||
		!strings.Contains(all, `Deployment/mimir`) || !strings.Contains(all, `"kurnik.run/object-store":"abc"`) {
		t.Errorf("patches:\n%s", all)
	}
	if !strings.Contains(all, `"kurnik.run/monitoring-series":"200000"`) ||
		!strings.Contains(all, `"limits":{"memory":"3584Mi"}`) || strings.Contains(all, "instance-limits") {
		t.Errorf("Mimir is not sized for the default series:\n%s", all)
	}
	_, all = read(monitoringOptions{enabled: true, address: "metrics.example.org:443"}.monitoringOverlay("op", "x"))
	if !strings.Contains(all, `"/spec/dnsNames/-","value":"metrics.example.org"`) {
		t.Errorf("patches:\n%s", all)
	}
	ov, all = read(monitoringOptions{storageSize: "50Gi"}.objectStoreOverlay("abc"), nil)
	if strings.Join(ov.Resources, ",") != "../config/monitoring/object-store" || !strings.Contains(all, `"50Gi"`) ||
		!strings.Contains(all, `"kurnik.run/object-store":"abc"`) {
		t.Errorf("object store overlay %+v %s", ov, all)
	}
}

func TestMonitoringFill(t *testing.T) {
	site := previous{url: "https://192.0.2.10:30443", s3: map[string][]byte{"MIMIR_S3_ENDPOINT": []byte("s3.example.org")}}
	o := monitoringOptions{enabled: true}
	o.fill(site)
	if o.address != "192.0.2.10:30443" || !o.keepSiteS3 || !o.site() {
		t.Errorf("a re-run without options forgets the earlier ones: %+v", o)
	}
	o = monitoringOptions{enabled: true, address: "198.51.100.1"}
	o.fill(previous{url: "https://192.0.2.10:30443", s3: map[string][]byte{"MIMIR_S3_ENDPOINT": []byte(bundledEndpoint)}})
	if o.address != "198.51.100.1" || o.keepSiteS3 || o.site() {
		t.Errorf("options given must win; bundled stays bundled: %+v", o)
	}
	if hashEnv(map[string]string{"a": "1"}) == hashEnv(map[string]string{"a": "2"}) {
		t.Error("the object store hash does not change with the settings")
	}
}

func TestImageRef(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io/x/op:v1": "ghcr.io/x/op v1", "reg:5000/op:v1": "reg:5000/op v1", "reg:5000/op": "reg:5000/op latest",
	} {
		n, tg := imageRef(in)
		if n+" "+tg != want {
			t.Errorf("%s: %s %s", in, n, tg)
		}
	}
}

func TestSeaweedS3Config(t *testing.T) {
	b, err := seaweedS3Config("mimir", "s3cret", "0ther")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"accessKey":"mimir"`, `"secretKey":"s3cret"`, `"Write:mimir"`,
		`"secretKey":"0ther"`, `"Write:kurnik-etcd"`} {
		if !strings.Contains(s, want) {
			t.Errorf("%s lacks %s", s, want)
		}
	}
	if strings.Contains(s, `"Admin"`) || strings.Contains(s, `"Write"`) {
		t.Errorf("an action without a bucket reaches every bucket: %s", s)
	}
}

func TestHasBucket(t *testing.T) {
	out := "  mimir\tsize:0\tlogical:0\tchunk:0\n  mimir-old\tsize:0\n"
	if !hasBucket(out, "mimir") || hasBucket(out, "mim") || hasBucket("", "mimir") {
		t.Error("hasBucket misreads weed shell")
	}
}

// Mimir's size follows the series it is sized for; the series given or
// kept from an earlier run win over the default.
func TestMonitoringSeries(t *testing.T) {
	small, large := sizeMimir(50000), sizeMimir(1000000)
	if small.memRequestMiB >= large.memRequestMiB || small.memLimitMiB < small.memRequestMiB*3/2 ||
		large.memLimitMiB%256 != 0 || large.cpuMillicores <= small.cpuMillicores {
		t.Errorf("sizes %+v %+v", small, large)
	}
	o := monitoringOptions{enabled: true}
	o.fill(previous{series: 500000})
	if o.series != 500000 {
		t.Errorf("a re-run forgets the series: %d", o.series)
	}
	o = monitoringOptions{enabled: true, series: 300000}
	o.fill(previous{series: 500000})
	if o.series != 300000 {
		t.Errorf("the option given must win: %d", o.series)
	}
	if err := (monitoringOptions{enabled: true, series: 5}).validate(); err == nil {
		t.Error("5 series accepted")
	}
	o = monitoringOptions{enabled: true}
	o.fill(previous{series: 5})
	if o.series != 0 {
		t.Errorf("an implausible earlier value was kept: %d", o.series)
	}
	if got := sumQuotas("100000\n250000\n\n"); got != 350000 {
		t.Errorf("sumQuotas = %d", got)
	}
}
