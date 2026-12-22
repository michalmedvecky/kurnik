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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

const (
	keyAPIVersion = "apiVersion"
	keyMetadata   = "metadata"
	keyURL        = "url"
	keyVersion    = "version"
)

type setupConnectRequest struct {
	URL      string `json:"url"`
	Token    string `json:"token"` // user@realm!name=secret
	CABundle string `json:"caBundle"`
	// Fingerprint is the SHA-256 of the certificate the administrator
	// confirmed, needed when it does not verify against a CA.
	Fingerprint string `json:"fingerprint"`
}

// setupProxmox is the connection to Proxmox with the administrator token.
// It exists only in memory and is dropped when setup is done.
type setupProxmox struct {
	url, tokenID, secret string
	caBundle             string
	insecure             bool
	// caRead says the wizard read caBundle from Proxmox itself; caNote why
	// it could not, when the installation is left without verification.
	caRead               bool
	caNote               string
	version, fingerprint string
	expires              int64
	marked               bool
	client               *proxmox.Client
}

// adminPrivileges are what `kurnik init` needs on /; a token without them
// is refused before anything is installed.
var adminPrivileges = []string{"Permissions.Modify", "Sys.Modify", "Datastore.Allocate", "Pool.Allocate",
	"User.Modify", "SDN.Allocate", "VM.Allocate"}

func connectProxmox(ctx context.Context, req setupConnectRequest) (*setupProxmox, error) {
	u, err := endpointURL(req.URL)
	if err != nil {
		return nil, err
	}
	id, secret, ok := strings.Cut(strings.TrimSpace(req.Token), "=")
	if !ok || !strings.Contains(id, "!") || secret == "" {
		return nil, errors.New("the token must be one line user@realm!tokenname=secret, as pveum prints it")
	}
	px := &setupProxmox{url: u, tokenID: id, secret: secret, caBundle: strings.TrimSpace(req.CABundle)}
	fp, verified, err := presentedCertificate(ctx, u, px.caBundle)
	if err != nil {
		return nil, err
	}
	px.fingerprint = fp
	if !verified {
		confirmed := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(req.Fingerprint), " ", ""))
		if confirmed != fp {
			return nil, fmt.Errorf("the certificate of %s (SHA-256 %s) is neither trusted nor the one you "+
				"confirmed; paste the cluster's CA (on a Proxmox node: cat /etc/pve/pve-root-ca.pem), or compare "+
				"the fingerprint with the node's System, Certificates and confirm it", u, fp)
		}
		px.insecure = true
	}
	px.client, err = proxmox.NewClient(u, id, secret, []byte(px.caBundle), false, nil)
	if err != nil {
		return nil, err
	}
	if px.insecure {
		// The token goes only to the certificate the administrator
		// confirmed, on every connection.
		px.client.HTTP.Transport = &http.Transport{TLSClientConfig: pinnedTLS(fp)}
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := px.client.Get(ctx, "/version", nil, &v); err != nil {
		return nil, fmt.Errorf("the Proxmox API at %s did not accept the token: %w", u, err)
	}
	px.version = v.Version
	var perms map[string]map[string]int
	if err := px.client.Get(ctx, "/access/permissions", url.Values{"path": {"/"}}, &perms); err != nil {
		return nil, fmt.Errorf("reading the token's privileges: %w", err)
	}
	var missing []string
	for _, p := range adminPrivileges {
		if perms["/"][p] == 0 {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the token lacks %s on /; kurnik init needs a token with Administrator on / "+
			"(privilege separation off, or the same grant on the token)", strings.Join(missing, ", "))
	}
	user, name, _ := strings.Cut(id, "!")
	var tok struct {
		Expire int64 `json:"expire"`
	}
	if px.client.Get(ctx, "/access/users/"+url.PathEscape(user)+"/token/"+url.PathEscape(name), nil, &tok) == nil {
		px.expires = tok.Expire
	}
	if px.insecure {
		px.readClusterCA(ctx)
	}
	return px, nil
}

// readClusterCA reads the cluster's CA (pve-root-ca.pem) through the API,
// over the connection pinned to the confirmed certificate, and keeps it as
// caBundle when the presented certificate verifies against it for this
// address: the installation then verifies Proxmox instead of skipping
// verification. Otherwise it records why, and the installation stays on
// insecureSkipVerify.
func (px *setupProxmox) readClusterCA(ctx context.Context) {
	var nodes []struct {
		Node   string `json:"node"`
		Status string `json:"status"`
	}
	if err := px.client.Get(ctx, "/nodes", nil, &nodes); err != nil {
		px.caNote = "could not list the nodes to read the cluster's CA: " + err.Error()
		return
	}
	var ca string
	for _, n := range nodes {
		if n.Status != "online" {
			continue
		}
		var certs []struct {
			Filename string `json:"filename"`
			PEM      string `json:"pem"`
		}
		if px.client.Get(ctx, "/nodes/"+url.PathEscape(n.Node)+"/certificates/info", nil, &certs) != nil {
			continue
		}
		for _, c := range certs {
			if c.Filename == "pve-root-ca.pem" && strings.TrimSpace(c.PEM) != "" {
				ca = strings.TrimSpace(c.PEM)
			}
		}
		if ca != "" {
			break
		}
	}
	if ca == "" {
		px.caNote = "Proxmox did not give its CA (pve-root-ca.pem)"
		return
	}
	fp, verified, err := presentedCertificate(ctx, px.url, ca)
	switch {
	case err != nil:
		px.caNote = "checking the certificate against the cluster's CA: " + err.Error()
	case fp != px.fingerprint:
		px.caNote = "the certificate changed while connecting"
	case !verified:
		px.caNote = "the certificate of " + px.url + " is not signed by the cluster's CA for this address " +
			"(a certificate of your own, or the address is not in it)"
	default:
		px.caBundle, px.insecure, px.caRead = ca, false, true
	}
}

// endpointURL turns "pve1.example.com" or "https://pve1:8006/" into
// https://host:8006.
func endpointURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("give the address of a Proxmox node")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != schemeHTTPS || u.Hostname() == "" {
		return "", fmt.Errorf("%q is not an https address of a Proxmox node", s)
	}
	port := u.Port()
	if port == "" {
		port = "8006"
	}
	return "https://" + net.JoinHostPort(u.Hostname(), port), nil
}

// presentedCertificate returns the fingerprint of the certificate Proxmox
// presents and whether it verifies against caPEM (or the system's roots).
func presentedCertificate(ctx context.Context, endpoint, caPEM string) (string, bool, error) {
	u, _ := url.Parse(endpoint)
	// Verification is done below, by hand: this dial only reads the
	// certificate, to show its fingerprint.
	cfg := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // see above
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: cfg}
	conn, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return "", false, fmt.Errorf("cannot reach %s: %w", endpoint, err)
	}
	defer func() { _ = conn.Close() }()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", false, fmt.Errorf("%s presented no certificate", endpoint)
	}
	opts := x509.VerifyOptions{DNSName: u.Hostname(), Intermediates: x509.NewCertPool()}
	for _, c := range certs[1:] {
		opts.Intermediates.AddCert(c)
	}
	if caPEM != "" {
		opts.Roots = x509.NewCertPool()
		if !opts.Roots.AppendCertsFromPEM([]byte(caPEM)) {
			return "", false, errors.New("the CA you pasted holds no PEM certificate")
		}
	}
	_, verr := certs[0].Verify(opts)
	return fingerprint(certs[0].Raw), verr == nil, nil
}

// pinnedTLS accepts exactly the certificate with SHA-256 fp.
func pinnedTLS(fp string) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true, //nolint:gosec // pinned below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || fingerprint(raw[0]) != fp {
				return errors.New("the Proxmox certificate is not the one confirmed in the wizard")
			}
			return nil
		}}
}

func (px *setupProxmox) summary() map[string]any {
	m := map[string]any{keyURL: px.url, keyVersion: px.version, "tokenID": px.tokenID,
		"fingerprint": px.fingerprint, "insecure": px.insecure, "caFromProxmox": px.caRead}
	if px.insecure {
		m["note"] = "kurnik will not verify the certificate of Proxmox (" + px.caNote + "); paste the CA " +
			"that signed it to have it verified"
	}
	switch {
	case px.expires == 0:
		m["warning"] = "this token never expires; give it an expiry (pveum user token add ... --expire), " +
			"and delete it at the end in any case"
	case time.Until(time.Unix(px.expires, 0)) > 24*time.Hour:
		m["warning"] = "this token is valid for more than a day; delete it at the end"
	}
	return m
}

type setupDiscovery struct {
	Nodes        []string       `json:"nodes"`
	Storages     []setupStorage `json:"storages"`
	Zones        []string       `json:"zones"`
	Pools        []string       `json:"pools"`
	VMIDRange    proxmoxVMIDs   `json:"vmidRange"`
	TemplateVMID int            `json:"templateVMID"`
	Defaults     setupDefaults  `json:"defaults"`
	Offline      []string       `json:"offline,omitempty"`
}

type setupStorage struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Shared  bool   `json:"shared"`
	Content string `json:"content"`
}

type proxmoxVMIDs struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type setupDefaults struct {
	Name         string `json:"name"`
	TemplatePool string `json:"templatePool"`
}

func (px *setupProxmox) discover(ctx context.Context) (*setupDiscovery, error) {
	d := &setupDiscovery{Defaults: setupDefaults{Name: "main", TemplatePool: "kurnik-images"}}
	var nodes []struct {
		Node   string `json:"node"`
		Status string `json:"status"`
	}
	if err := px.client.Get(ctx, "/nodes", nil, &nodes); err != nil {
		return nil, err
	}
	for _, n := range nodes {
		d.Nodes = append(d.Nodes, n.Node)
		if n.Status != "online" {
			d.Offline = append(d.Offline, n.Node)
		}
	}
	var storages []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
		Shared  int    `json:"shared"`
		Content string `json:"content"`
	}
	if err := px.client.Get(ctx, "/storage", nil, &storages); err != nil {
		return nil, err
	}
	for _, s := range storages {
		if slices.Contains(strings.Split(s.Content, ","), "images") {
			d.Storages = append(d.Storages, setupStorage{ID: s.Storage, Type: s.Type, Shared: s.Shared == 1,
				Content: s.Content})
		}
	}
	var zones []struct {
		Zone string `json:"zone"`
	}
	if err := px.client.Get(ctx, "/cluster/sdn/zones", nil, &zones); err != nil {
		return nil, err
	}
	for _, z := range zones {
		d.Zones = append(d.Zones, z.Zone)
	}
	var pools []struct {
		PoolID string `json:"poolid"`
	}
	if err := px.client.Get(ctx, "/pools", nil, &pools); err != nil {
		return nil, err
	}
	for _, p := range pools {
		d.Pools = append(d.Pools, p.PoolID)
	}
	var vms []struct {
		VMID int `json:"vmid"`
	}
	if err := px.client.Get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &vms); err != nil {
		return nil, err
	}
	used := make([]int, 0, len(vms))
	for _, v := range vms {
		used = append(used, v.VMID)
	}
	d.VMIDRange, d.TemplateVMID = suggestVMIDs(used)
	slices.Sort(d.Nodes)
	return d, nil
}

// suggestVMIDs finds the first block of 1000 VMIDs, from 1000 on, that no
// VM uses: its first 100 for templates (the first one suggested), the rest
// for clusters.
func suggestVMIDs(used []int) (proxmoxVMIDs, int) {
	for start := 1000; start < 1_000_000; start += 1000 {
		free := true
		for _, id := range used {
			if id >= start && id < start+1000 {
				free = false
				break
			}
		}
		if free {
			return proxmoxVMIDs{Start: start + 100, End: start + 999}, start + 1
		}
	}
	return proxmoxVMIDs{}, 0
}

// tokenWorks tells whether Proxmox still accepts the administrator token.
func (px *setupProxmox) tokenWorks(ctx context.Context) (bool, error) {
	err := px.client.Get(ctx, "/version", nil, nil)
	var api *proxmox.APIError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &api) && api.Status == http.StatusUnauthorized:
		return false, nil
	default:
		return false, fmt.Errorf("could not check the token: %w", err)
	}
}

// markAppliance tags this VM and adds a note to it in Proxmox. It returns
// what the administrator should know when that did not work; the install
// does not depend on it.
func (px *setupProxmox) markAppliance(ctx context.Context, uuidFn func() (string, error), address string) string {
	uuid, err := uuidFn()
	if err != nil || uuid == "" {
		return "could not read this VM's SMBIOS UUID, so it was not tagged in Proxmox"
	}
	vm, ok, err := px.client.FindVMBySMBIOS(ctx, uuid)
	if err != nil || !ok {
		return "did not find this VM in Proxmox by its SMBIOS UUID, so it was not tagged"
	}
	c := *px.client
	c.Guard = &proxmox.Guard{ApplianceVMID: vm.VMID}
	note := fmt.Sprintf("**kurnik appliance**: runs the management cluster of this kurnik installation; "+
		"it holds every tenant's Proxmox tokens, so keep it in a pool only administrators can reach. "+
		"Address: %s. Docs: https://github.com/michalmedvecky/kurnik/tree/main/docs", address)
	if err := c.MarkAppliance(ctx, vm, note); err != nil {
		return fmt.Sprintf("could not tag VM %d in Proxmox: %v", vm.VMID, err)
	}
	return ""
}

type setupEnvironment struct {
	Name          string   `json:"name"`
	Nodes         []string `json:"nodes"`
	Storage       []string `json:"storage"`
	Zone          string   `json:"zone"`
	TemplatePool  string   `json:"templatePool"`
	DNSServers    []string `json:"dnsServers"`
	VMIDStart     int      `json:"vmidStart"`
	VMIDEnd       int      `json:"vmidEnd"`
	OIDCIssuerURL string   `json:"oidcIssuerURL"`
	OIDCClientID  string   `json:"oidcClientID"`
	// MonitoringSeries sizes managed monitoring; 0 keeps init's default.
	MonitoringSeries int `json:"monitoringSeries"`
}

var reDNSLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// yaml checks the answers and writes the ProxmoxEnvironment `kurnik init`
// takes. The token is not in it: init gets it on standard input.
func (e setupEnvironment) yaml(px *setupProxmox) ([]byte, error) {
	var errs []string
	if !reDNSLabel.MatchString(e.Name) {
		errs = append(errs, "the name must be a DNS label (lower-case letters, digits, -)")
	}
	if len(e.Nodes) == 0 {
		errs = append(errs, "choose at least one node")
	}
	if len(e.Storage) == 0 {
		errs = append(errs, "choose at least one storage for disks")
	}
	if e.Zone == "" {
		errs = append(errs, "choose the SDN zone for tenant networks")
	}
	if e.TemplatePool == "" {
		errs = append(errs, "give the pool for node templates")
	}
	if len(e.DNSServers) == 0 {
		errs = append(errs, "give at least one DNS server for the clusters")
	}
	for _, d := range e.DNSServers {
		if _, err := netip.ParseAddr(d); err != nil {
			errs = append(errs, fmt.Sprintf("DNS server %q is not an IP address", d))
		}
	}
	if e.VMIDStart < 100 || e.VMIDEnd <= e.VMIDStart || e.VMIDEnd-e.VMIDStart < 99 {
		errs = append(errs, "the VMID range needs at least 100 IDs, from 100 up")
	}
	if (e.OIDCIssuerURL == "") != (e.OIDCClientID == "") ||
		(e.OIDCIssuerURL != "" && !strings.HasPrefix(e.OIDCIssuerURL, "https://")) {
		errs = append(errs, "OpenID Connect needs an https:// issuer URL and a client ID, or neither")
	}
	if e.MonitoringSeries < 0 {
		errs = append(errs, "the monitoring size cannot be negative")
	}
	if len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	endpoint := map[string]any{"urls": []string{px.url}}
	if px.caBundle != "" {
		endpoint["caBundle"] = px.caBundle
	} else if px.insecure {
		endpoint["insecureSkipVerify"] = true
	}
	return yaml.Marshal(map[string]any{
		keyAPIVersion: "kurnik.run/v1alpha1",
		keyKind:       "ProxmoxEnvironment",
		keyMetadata:   map[string]any{keyName: e.Name},
		"spec": map[string]any{
			"endpoint":     endpoint,
			"nodes":        e.Nodes,
			"templatePool": e.TemplatePool,
			"storage":      e.Storage,
			"network":      map[string]any{"zone": e.Zone, "dnsServers": e.DNSServers},
			"vmidRange":    map[string]any{"start": e.VMIDStart, "end": e.VMIDEnd},
		},
	})
}
