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
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// setupFakePVE answers the calls kurnik setup makes. deleted makes the
// token stop working.
type setupFakePVE struct {
	mu      sync.Mutex
	deleted bool
	privs   map[string]int
	puts    []url.Values
	// rootCA, when set, is what certificates/info gives as pve-root-ca.pem.
	rootCA string
}

func (f *setupFakePVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleted || r.Header.Get("Authorization") != "PVEAPIToken=root@pam!setup=s3cret" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	data := map[string]any{
		"/api2/json/version":            map[string]any{"version": "9.3.1"},
		"/api2/json/access/permissions": map[string]any{"/": f.privs},
		"/api2/json/access/users/root@pam/token/setup": map[string]any{
			"expire": time.Now().Add(time.Hour).Unix()},
		"/api2/json/nodes": []any{map[string]any{"node": "pve1", "status": "online"},
			map[string]any{"node": "pve2", "status": "offline"}},
		"/api2/json/storage": []any{map[string]any{"storage": "local", "type": "dir", "content": "iso,import"},
			map[string]any{"storage": "shared", "type": "lvm", "shared": 1, "content": "images"}},
		"/api2/json/cluster/sdn/zones": []any{map[string]any{"zone": "kurnik"}},
		"/api2/json/pools":             []any{map[string]any{"poolid": "dev"}},
		"/api2/json/cluster/resources": []any{map[string]any{"vmid": 100, "node": "pve1", "type": "qemu"},
			map[string]any{"vmid": 1500, "node": "pve1", "type": "qemu"}},
		"/api2/json/nodes/pve1/qemu/100/config":  map[string]any{"smbios1": "uuid=aaaa"},
		"/api2/json/nodes/pve1/qemu/1500/config": map[string]any{"smbios1": "uuid=ABCD-1234", "tags": "x"},
	}
	if f.rootCA != "" {
		data["/api2/json/nodes/pve1/certificates/info"] = []any{
			map[string]any{"filename": "pve-root-ca.pem", "pem": f.rootCA},
			map[string]any{"filename": "pve-ssl.pem", "pem": "not this one"}}
	}
	if r.Method == http.MethodPut {
		_ = r.ParseForm()
		f.puts = append(f.puts, r.PostForm)
		_, _ = w.Write([]byte(`{"data":null}`))
		return
	}
	d, ok := data[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": d})
}

func adminPrivs() map[string]int {
	m := map[string]int{}
	for _, p := range adminPrivileges {
		m[p] = 1
	}
	return m
}

type setupHarness struct {
	t      *testing.T
	s      *setupServer
	srv    *httptest.Server
	cookie *http.Cookie
	now    time.Time
	initIn chan string
	exited bool
}

func newSetupHarness(t *testing.T) *setupHarness {
	t.Helper()
	h := &setupHarness{t: t, now: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), initIn: make(chan string, 1)}
	h.s = &setupServer{stateDir: t.TempDir(), sessions: map[string]time.Time{}, address: "192.0.2.10",
		version: version,
		now:     func() time.Time { return h.now },
		uuid:    func() (string, error) { return "abcd-1234", nil },
		exit:    func() { h.exited = true },
		runInit: func(_ context.Context, args []string, stdin string, out io.Writer) error {
			h.initIn <- stdin
			_, _ = fmt.Fprintf(out, "ran %s\nkurnik is installed", strings.Join(args, " "))
			return nil
		}}
	if err := h.s.loadCode(); err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewTLSServer(h.s.handler())
	t.Cleanup(h.srv.Close)
	return h
}

func (h *setupHarness) do(method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, r)
	req.Header.Set("X-Kurnik-Setup", "1")
	if h.cookie != nil {
		req.AddCookie(h.cookie)
	}
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	for _, c := range resp.Cookies() {
		if c.Name == setupCookie {
			h.cookie = c
		}
	}
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func (h *setupHarness) login() {
	h.t.Helper()
	if code, m := h.do("POST", "/api/login", map[string]string{"code": h.s.code}); code != 200 {
		h.t.Fatalf("login: %d %v", code, m)
	}
}

func TestSetupNeedsCode(t *testing.T) {
	h := newSetupHarness(t)
	if code, _ := h.do("GET", "/api/state", nil); code != http.StatusUnauthorized {
		t.Fatalf("state without session: %d", code)
	}
	req, _ := http.NewRequest("POST", h.srv.URL+"/api/login", strings.NewReader(`{"code":"x"}`))
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without the setup header: %d", resp.StatusCode)
	}
	first := h.s.code
	wrong := map[string]string{"code": "wrong"}
	for i := 1; i <= setupFreeFails; i++ {
		if code, _ := h.do("POST", "/api/login", wrong); code != 401 {
			t.Fatalf("wrong code %d: %d", i, code)
		}
		if code, _ := h.do("POST", "/api/login", map[string]string{"code": first}); code != 429 {
			t.Fatalf("a try right after a wrong one was looked at: %d", code)
		}
		h.now = h.now.Add(time.Second)
	}
	if code, _ := h.do("POST", "/api/login", wrong); code != 401 {
		t.Fatal("wrong code after the free tries")
	}
	h.now = h.now.Add(time.Second)
	if code, _ := h.do("POST", "/api/login", wrong); code != 429 {
		t.Fatal("the delay did not grow")
	}
	if h.s.code != first {
		t.Fatal("wrong codes replaced the code: anyone could keep the administrator out")
	}
	// Spaces and upper case are accepted, and the code is single use.
	h.now = h.now.Add(time.Minute)
	good := h.s.code
	typed := strings.ToUpper(strings.ReplaceAll(good, "-", " "))
	if code, _ := h.do("POST", "/api/login", map[string]string{"code": typed}); code != 200 {
		t.Fatalf("right code refused: %d", code)
	}
	if h.s.code == good {
		t.Fatal("code not replaced after use")
	}
	b, _ := os.ReadFile(filepath.Join(h.s.stateDir, setupCodeFile))
	if strings.TrimSpace(string(b)) != h.s.code {
		t.Fatal("code file not updated")
	}
	if code, _ := h.do("GET", "/api/state", nil); code != 200 {
		t.Fatalf("state with session: %d", code)
	}
}

// Wrong codes from one address must not delay a sign-in from another.
func TestSetupWrongCodesDelayOnlyTheirSource(t *testing.T) {
	h := newSetupHarness(t)
	login := func(from, code string) int {
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"code":"`+code+`"}`))
		r.RemoteAddr = from
		w := httptest.NewRecorder()
		h.s.login(w, r)
		return w.Code
	}
	for range 20 {
		if got := login("192.0.2.66:1000", "wrong"); got != 401 {
			t.Fatalf("wrong code: %d", got)
		}
		h.now = h.now.Add(64 * time.Second)
	}
	login("192.0.2.66:1000", "wrong")
	if got := login("192.0.2.66:2000", h.s.code); got != 429 {
		t.Fatalf("another port of the same address: %d", got)
	}
	login("[2001:db8::1]:1000", "wrong")
	if got := login("[2001:db8::ffff]:1000", h.s.code); got != 429 {
		t.Fatalf("another address of the same /64: %d", got)
	}
	if got := login("192.0.2.10:1000", h.s.code); got != 200 {
		t.Fatalf("right code from another address: %d", got)
	}
	// Memory stays bounded, whoever sends the wrong codes.
	for i := range setupMaxSources + 10 {
		login(fmt.Sprintf("10.%d.%d.%d:1", i>>16, i>>8&255, i&255), "wrong")
	}
	if n := len(h.s.sources); n > setupMaxSources {
		t.Fatalf("%d sources remembered", n)
	}
}

func TestSetupCodeExpires(t *testing.T) {
	h := newSetupHarness(t)
	old := h.s.code
	h.now = h.now.Add(setupCodeTTL)
	if code, _ := h.do("POST", "/api/login", map[string]string{"code": old}); code != 401 {
		t.Fatal("expired code accepted")
	}
	if h.s.code == old {
		t.Fatal("expired code not replaced")
	}
}

func TestSetupIssueFile(t *testing.T) {
	dir := t.TempDir()
	s := &setupServer{stateDir: dir, issueFile: filepath.Join(dir, "issue"), address: "192.0.2.10", now: time.Now}
	if err := s.loadCode(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.issueFile)
	if err != nil {
		t.Fatal(err)
	}
	_, fp, _ := s.certificate()
	for _, want := range []string{"https://192.0.2.10/", s.code, fp} {
		if !strings.Contains(string(b), want) {
			t.Errorf("banner lacks %q:\n%s", want, b)
		}
	}
	// A second start keeps the code and the certificate.
	s2 := &setupServer{stateDir: dir, now: time.Now}
	if err := s2.loadCode(); err != nil {
		t.Fatal(err)
	}
	_, fp2, _ := s2.certificate()
	if s2.code != s.code || fp2 != fp {
		t.Fatal("code or certificate changed on restart")
	}
}

func TestSetupInstallFlow(t *testing.T) {
	px := &setupFakePVE{privs: adminPrivs()}
	pxs := newFakePVE(t, px)
	h := newSetupHarness(t)
	h.login()

	code, m := h.do("POST", "/api/proxmox", map[string]any{"url": pxs.URL, "token": "root@pam!setup=s3cret"})
	if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(m["error"]), "neither trusted") {
		t.Fatalf("untrusted certificate: %d %v", code, m)
	}
	code, m = h.do("POST", "/api/proxmox/certificate", map[string]any{"url": pxs.URL})
	if code != 200 || m["verified"] != false || m["fingerprint"] != certFingerprint(pxs) {
		t.Fatalf("certificate: %d %v", code, m)
	}
	wrong := insecureConnect(pxs.URL)
	wrong["fingerprint"] = strings.Repeat("AB:", 31) + "AB"
	if code, _ := h.do("POST", "/api/proxmox", wrong); code != http.StatusBadRequest {
		t.Fatal("a wrong fingerprint was accepted")
	}
	code, m = h.do("POST", "/api/proxmox", insecureConnect(pxs.URL))
	if code != 200 || m["version"] != "9.3.1" || m["tokenID"] != "root@pam!setup" {
		t.Fatalf("connect: %d %v", code, m)
	}
	if strings.Contains(fmt.Sprint(m), "s3cret") {
		t.Fatal("the secret came back to the browser")
	}

	checkDiscover(t, h)

	// Before any install, and before its first line, lines is a list: the
	// page reads lines.length.
	if _, st := h.do("GET", "/api/install?from=0", nil); st["lines"] == nil {
		t.Fatalf("lines is not a list before the first line: %v", st)
	}

	env := map[string]any{"name": "main", "nodes": []string{"pve1"}, "storage": []string{"shared"}, "zone": "kurnik",
		"templatePool": "kurnik-images", "dnsServers": []string{"192.0.2.53"}, "vmidStart": 2100, "vmidEnd": 2999}
	bad := map[string]any{"name": "Main", "vmidStart": 5, "vmidEnd": 6, "dnsServers": []string{"dns"}}
	code, m = h.do("POST", "/api/install", bad)
	if code != 400 || !strings.Contains(fmt.Sprint(m["error"]), "DNS label") {
		t.Fatalf("bad answers: %d %v", code, m)
	}
	if code, m := h.do("POST", "/api/install", env); code != 200 {
		t.Fatalf("install: %d %v", code, m)
	}
	if stdin := <-h.initIn; stdin != "root@pam!setup=s3cret\n" {
		t.Fatalf("init got %q on stdin", stdin)
	}
	var st map[string]any
	for range 50 {
		_, st = h.do("GET", "/api/install?from=0", nil)
		if st["state"] == stateSucceeded {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	lines := fmt.Sprint(st["lines"])
	if st["state"] != stateSucceeded || !strings.Contains(lines, "--token-file - --platform-token narrow") ||
		!strings.Contains(lines, "--monitoring-address 192.0.2.10") {
		t.Fatalf("install state %v", st)
	}
	checkInitAccepts(t, lines)
	envFile, _ := os.ReadFile(filepath.Join(h.s.stateDir, setupEnvFile))
	for _, want := range []string{"kind: ProxmoxEnvironment", "insecureSkipVerify: true", "start: 2100", pxs.URL} {
		if !strings.Contains(string(envFile), want) {
			t.Errorf("environment.yaml lacks %q:\n%s", want, envFile)
		}
	}
	filepath.WalkDir(h.s.stateDir, func(p string, d os.DirEntry, _ error) error { //nolint:errcheck
		if b, _ := os.ReadFile(p); !d.IsDir() && strings.Contains(string(b), "s3cret") {
			t.Errorf("the token secret is on disk in %s", p)
		}
		return nil
	})

	checkFinish(t, h, px)
}

func TestSetupRefusesWeakToken(t *testing.T) {
	privs := adminPrivs()
	delete(privs, "Permissions.Modify")
	pxs := newFakePVE(t, &setupFakePVE{privs: privs})
	h := newSetupHarness(t)
	h.login()
	code, m := h.do("POST", "/api/proxmox", insecureConnect(pxs.URL))
	if code != 400 || !strings.Contains(fmt.Sprint(m["error"]), "Permissions.Modify") {
		t.Fatalf("weak token: %d %v", code, m)
	}
}

func TestSuggestVMIDs(t *testing.T) {
	r, tmpl := suggestVMIDs([]int{100, 1000, 2999, 3500})
	if r.Start != 4100 || r.End != 4999 || tmpl != 4001 {
		t.Fatalf("got %v %d", r, tmpl)
	}
}

func TestEndpointURL(t *testing.T) {
	for in, want := range map[string]string{
		"pve1.example.com":               "https://pve1.example.com:8006",
		"https://pve1.example.com:8006/": "https://pve1.example.com:8006",
		"192.0.2.4:443":                  "https://192.0.2.4:443",
	} {
		if got, err := endpointURL(in); err != nil || got != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	if _, err := endpointURL("http://pve1"); err == nil {
		t.Error("http accepted")
	}
}

func TestReadTokenStdin(t *testing.T) {
	r, w, _ := os.Pipe()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	_, _ = w.WriteString("root@pam!setup=s3cret\n")
	_ = w.Close()
	id, secret, err := readToken("-")
	if err != nil || id != "root@pam!setup" || secret != "s3cret" {
		t.Fatalf("%s %s %v", id, secret, err)
	}
}

// insecureConnect connects to the fake with its fingerprint confirmed;
// fakeFingerprint is set by the test that starts the fake.
func insecureConnect(u string) map[string]any {
	return map[string]any{"url": u, "token": "root@pam!setup=s3cret", "fingerprint": fakeFingerprint[u]}
}

var fakeFingerprint = map[string]string{}

func certFingerprint(s *httptest.Server) string { return fingerprint(s.Certificate().Raw) }

func newFakePVE(t *testing.T, f *setupFakePVE) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(f)
	t.Cleanup(s.Close)
	fakeFingerprint[s.URL] = certFingerprint(s)
	return s
}

// checkFinish: while the token works, setup is not done and the VM is
// tagged once; once it is deleted, setup ends for good.
func checkFinish(t *testing.T, h *setupHarness, px *setupFakePVE) {
	t.Helper()
	code, m := h.do("POST", "/api/finish", nil)
	if code != 200 || m["tokenDeleted"] != false || m["deleteCommand"] != "pveum user token remove root@pam setup" {
		t.Fatalf("finish with a live token: %d %v", code, m)
	}
	if len(px.puts) != 1 || px.puts[0].Get("tags") != "x;kurnik-appliance" ||
		!strings.Contains(px.puts[0].Get("description"), "kurnik appliance") {
		t.Fatalf("appliance VM marked with %v", px.puts)
	}
	px.mu.Lock()
	px.deleted = true
	px.mu.Unlock()
	code, m = h.do("POST", "/api/finish", nil)
	if code != 200 || m["tokenDeleted"] != true || !h.exited {
		t.Fatalf("finish after delete: %d %v exited=%v", code, m, h.exited)
	}
	if _, err := os.Stat(filepath.Join(h.s.stateDir, setupDoneFile)); err != nil {
		t.Fatal("setup-done not written")
	}
	if code, _ := h.do("GET", "/api/state", nil); code != http.StatusUnauthorized {
		t.Fatal("session survived the end of setup")
	}
	if err := runSetup([]string{"--state-dir", h.s.stateDir, "--listen", "127.0.0.1:0"}); err != nil {
		t.Fatalf("setup after done: %v", err)
	}
}

// checkInitAccepts parses the arguments setup gave init with init's own
// parser, and the environment file with init's reader.
func checkInitAccepts(t *testing.T, lines string) {
	t.Helper()
	i := strings.Index(lines, "ran ")
	j := strings.Index(lines[i:], " kurnik is installed")
	args := strings.Fields(strings.Trim(lines[i+4:i+j], "[]"))
	if args[0] != "init" {
		t.Fatalf("setup ran %v", args)
	}
	o, help, err := parseInit(args[1:])
	if err != nil || help || o.tokenFile != "-" || o.platformToken != platformNarrow {
		t.Fatalf("init refuses setup's arguments %v: %v", args, err)
	}
	if _, name, err := readEnvironment(o.environment); err != nil || name != "main" {
		t.Fatalf("init refuses setup's environment: %s %v", name, err)
	}
}

// The administrator confirms the fingerprint and pastes no CA: the wizard
// reads the cluster's CA from Proxmox and the installation verifies with
// it, unless the presented certificate does not verify against that CA.
func TestSetupReadsClusterCA(t *testing.T) {
	for _, tc := range []struct {
		name   string
		own    bool // the CA that Proxmox gives signed its certificate
		wantCA bool
	}{
		{"its own CA", true, true},
		{"another CA", false, false},
		{"no CA given", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			px := &setupFakePVE{privs: adminPrivs()}
			pxs := newFakePVE(t, px)
			signer := otherCA(t)
			if tc.own {
				signer = pxs.Certificate().Raw
			}
			px.mu.Lock()
			if tc.name != "no CA given" {
				px.rootCA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: signer}))
			}
			px.mu.Unlock()
			h := newSetupHarness(t)
			h.login()
			code, m := h.do("POST", "/api/proxmox", insecureConnect(pxs.URL))
			if code != 200 || m["insecure"] == tc.wantCA || m["caFromProxmox"] != tc.wantCA {
				t.Fatalf("connect: %d %v", code, m)
			}
			note, _ := m["note"].(string)
			wantNote := map[string]string{"another CA": "not signed", "no CA given": "did not give its CA"}[tc.name]
			if tc.wantCA != (note == "") || !strings.Contains(note, wantNote) {
				t.Fatalf("note %q", note)
			}
			env, err := setupEnvironment{Name: "main", Nodes: []string{"pve1"}, Storage: []string{"shared"}, Zone: "z",
				TemplatePool: "p", DNSServers: []string{"192.0.2.53"}, VMIDStart: 2100, VMIDEnd: 2999}.yaml(h.s.px)
			if tc.wantCA && h.s.px.caBundle != strings.TrimSpace(px.rootCA) {
				t.Fatalf("caBundle is not the CA Proxmox gave: %q", h.s.px.caBundle)
			}
			if err != nil || strings.Contains(string(env), "caBundle") != tc.wantCA ||
				strings.Contains(string(env), "insecureSkipVerify") == tc.wantCA {
				t.Fatalf("environment: %v\n%s", err, env)
			}
		})
	}
}

// otherCA is a CA certificate (DER) that signed nothing the tests serve.
func otherCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "another CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestSetupTrustedCA(t *testing.T) {
	pxs := newFakePVE(t, &setupFakePVE{privs: adminPrivs()})
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pxs.Certificate().Raw}))
	h := newSetupHarness(t)
	h.login()
	code, m := h.do("POST", "/api/proxmox/certificate", map[string]any{"url": pxs.URL, "caBundle": ca})
	if code != 200 || m["verified"] != true {
		t.Fatalf("certificate with CA: %d %v", code, m)
	}
	code, m = h.do("POST", "/api/proxmox", map[string]any{"url": pxs.URL, "token": "root@pam!setup=s3cret",
		"caBundle": ca})
	if code != 200 || m["insecure"] != false {
		t.Fatalf("connect with CA: %d %v", code, m)
	}
	env, err := setupEnvironment{Name: "main", Nodes: []string{"pve1"}, Storage: []string{"shared"}, Zone: "z",
		TemplatePool: "p", DNSServers: []string{"192.0.2.53"}, VMIDStart: 2100, VMIDEnd: 2999}.yaml(h.s.px)
	if err != nil || !strings.Contains(string(env), "caBundle") || strings.Contains(string(env), "insecure") {
		t.Fatalf("environment with CA: %v\n%s", err, env)
	}
}

func TestSetupFinishOnce(t *testing.T) {
	px := &setupFakePVE{privs: adminPrivs(), deleted: false}
	pxs := newFakePVE(t, px)
	h := newSetupHarness(t)
	exits := 0
	h.s.exit = func() { exits++ }
	h.login()
	if code, m := h.do("POST", "/api/proxmox", insecureConnect(pxs.URL)); code != 200 {
		t.Fatalf("connect: %d %v", code, m)
	}
	h.s.mu.Lock()
	h.s.install.state = stateSucceeded
	h.s.mu.Unlock()
	px.mu.Lock()
	px.deleted = true
	px.mu.Unlock()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { h.do("POST", "/api/finish", nil) })
	}
	wg.Wait()
	if exits != 1 {
		t.Fatalf("setup ended %d times", exits)
	}
	if _, err := os.Stat(filepath.Join(h.s.stateDir, setupCodeFile)); !os.IsNotExist(err) {
		t.Fatal("the setup code outlived setup")
	}
}

func checkDiscover(t *testing.T, h *setupHarness) {
	t.Helper()
	code, m := h.do("GET", "/api/discover", nil)
	if code != 200 {
		t.Fatalf("discover: %d %v", code, m)
	}
	if fmt.Sprint(m["nodes"]) != "[pve1 pve2]" || fmt.Sprint(m["offline"]) != "[pve2]" ||
		!strings.Contains(fmt.Sprint(m["storages"]), "shared") || strings.Contains(fmt.Sprint(m["storages"]), "local") {
		t.Fatalf("discover: %v", m)
	}
	if r := m["vmidRange"].(map[string]any); r["start"] != float64(2100) || r["end"] != float64(2999) {
		t.Fatalf("suggested range %v", r)
	}
}

func TestSetupUpgrade(t *testing.T) {
	px := &setupFakePVE{privs: adminPrivs()}
	pxs := newFakePVE(t, px)
	h := newSetupHarness(t)
	dir := h.s.stateDir
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := "apiVersion: kurnik.run/v1alpha1\nkind: ProxmoxEnvironment\nmetadata: {name: main}\n" +
		"spec:\n  endpoint:\n    urls: [" + pxs.URL + "]\n    insecureSkipVerify: true\n"
	write(setupEnvFile, env)
	write(setupDoneFile, "2026-12-01T00:00:00Z\n")

	write(setupVersionFile, version+"\n")
	if needed, err := h.s.decide(); err != nil || needed {
		t.Fatalf("same version: needed=%v %v", needed, err)
	}
	write(setupVersionFile, "v99.0.0\n")
	h.s.version = "v0.2.0"
	if _, err := h.s.decide(); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("downgrade: %v", err)
	}
	h.s.version = version
	_ = os.Remove(filepath.Join(dir, setupEnvFile))
	write(setupVersionFile, "v0.0.1\n")
	if _, err := h.s.decide(); err == nil {
		t.Fatal("upgrade without environment.yaml")
	}
	write(setupEnvFile, env)
	if needed, err := h.s.decide(); err != nil || !needed || !h.s.upgrade {
		t.Fatalf("older version: needed=%v upgrade=%v %v", needed, h.s.upgrade, err)
	}

	h.login()
	_, st := h.do("GET", "/api/state", nil)
	if st["upgrade"] != true || st["installedVersion"] != "v0.0.1" || st["endpoint"] != pxs.URL {
		t.Fatalf("state %v", st)
	}
	other := insecureConnect("https://192.0.2.99:8006")
	if code, _ := h.do("POST", "/api/proxmox", other); code != 400 {
		t.Fatal("upgrade connected to another endpoint")
	}
	if code, m := h.do("POST", "/api/proxmox", insecureConnect(pxs.URL)); code != 200 {
		t.Fatalf("connect: %d %v", code, m)
	}
	inject := map[string]any{"name": "other", "monitoringSeries": 5, "oidcIssuerURL": "https://x.example.com",
		"oidcClientID": "x"}
	if code, m := h.do("POST", "/api/install", inject); code != 200 {
		t.Fatalf("upgrade: %d %v", code, m)
	}
	<-h.initIn
	var out map[string]any
	for range 50 {
		_, out = h.do("GET", "/api/install?from=0", nil)
		if out["state"] == stateSucceeded {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	lines := fmt.Sprint(out["lines"])
	if out["state"] != stateSucceeded || strings.Contains(lines, "--monitoring") || strings.Contains(lines, "--oidc") {
		t.Fatalf("upgrade run %v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, setupEnvFile)); string(b) != env {
		t.Fatalf("the upgrade changed the environment:\n%s", b)
	}
	px.mu.Lock()
	px.deleted = true
	px.mu.Unlock()
	if code, m := h.do("POST", "/api/finish", nil); code != 200 || m["tokenDeleted"] != true {
		t.Fatalf("finish: %d %v", code, m)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, setupVersionFile)); strings.TrimSpace(string(b)) != version {
		t.Fatalf("installed version %q", b)
	}
}
