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
	"cmp"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik"
	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// The web console in the management cluster (decision 0048): Headlamp with the
// kurnik plugin, in the namespace kurnik-console, where people sign in at the
// installation's identity provider. The management cluster's API server
// accepts their tokens, which is why nobody gets it without asking.
const (
	consoleNS   = "kurnik-console"
	consoleName = "kurnik-console"
	// consoleNodePort is where the console answers on this host
	// (config/console/console.yaml).
	consoleNodePort = 30444
	// consoleOwnTLS is the Secret with a certificate of the administrator's.
	consoleOwnTLS       = "kurnik-console-own-tls"
	consoleProviderCA   = "kurnik-console-provider-ca"
	consoleAdminBinding = "kurnik:console-admins"
	consoleCallback     = "/oidc-callback"

	defaultConsoleClient = "kurnik-console"
	// consoleNone takes back what an earlier run set.
	consoleNone = "none"
)

// defaultConsoleImage is the image of the CLI's own release.
func defaultConsoleImage() string { return "ghcr.io/michalmedvecky/kurnik-console:" + version }

type consoleInstall struct {
	url, clientID, adminGroup string
	certFile, keyFile         string
	image                     string
}

func (o *consoleInstall) flags(f *flag.FlagSet) {
	f.StringVar(&o.url, "console-url", "", fmt.Sprintf("install the web console in the management cluster; people "+
		"open it at this https:// address of this host (port %d) and sign in with the identity provider of "+
		"--oidc-issuer-url, whose tokens the management cluster then accepts", consoleNodePort))
	f.StringVar(&o.clientID, "console-client-id", "", "client ID of the web console at the identity provider: a public "+
		"client with PKCE, used by nothing else (default "+defaultConsoleClient+")")
	f.StringVar(&o.adminGroup, "console-admin-group", "", "group at the identity provider that manages every tenant and "+
		"cluster in the console; "+consoleNone+" takes the right from the group of an earlier run (default: no group, "+
		"tenants' owners only)")
	f.StringVar(&o.certFile, "console-cert-file", "", "PEM file with the console's certificate and its chain ; "+
		consoleNone+" goes back to the default, one from a CA that kurnik makes, which browsers do not know")
	f.StringVar(&o.keyFile, "console-key-file", "", "PEM file with the key of --console-cert-file")
	f.StringVar(&o.image, "console-image", defaultConsoleImage(), "image of the web console")
}

// given says whether an option asks for the console.
func (o consoleInstall) given() bool {
	return o.url != "" || o.clientID != "" || o.adminGroup != "" || o.certFile != "" || o.keyFile != "" ||
		o.image != defaultConsoleImage()
}

// validate checks what can be checked without the installation.
func (o consoleInstall) validate() error {
	if o.url != "" {
		if _, err := consoleAddress(o.url); err != nil {
			return err
		}
	}
	if strings.HasPrefix(o.adminGroup, "group:") || strings.HasPrefix(o.adminGroup, controller.OIDCPrefix) {
		return fmt.Errorf("--console-admin-group %q must be the group's name alone, as it stands in the token", o.adminGroup)
	}
	if o.certFile == consoleNone {
		if o.keyFile != "" {
			return errors.New("--console-cert-file none takes no --console-key-file")
		}
		return nil
	}
	if (o.certFile == "") != (o.keyFile == "") {
		return errors.New("--console-cert-file and --console-key-file are needed together")
	}
	if o.certFile != "" {
		if _, err := tls.LoadX509KeyPair(o.certFile, o.keyFile); err != nil {
			return fmt.Errorf("--console-cert-file and --console-key-file: %w", err)
		}
	}
	return nil
}

// consoleAddress returns the host of the console's address.
func consoleAddress(s string) (host string, err error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != schemeHTTPS || u.Hostname() == "" || strings.Trim(u.Path, "/") != "" ||
		u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("--console-url %q must be https://host[:port] without a path", s)
	}
	return u.Hostname(), nil
}

// fill takes what the options leave out from the installation, so a later run
// changes only what it names.
func (o *consoleInstall) fill(data map[string]string) {
	o.url = strings.TrimRight(cmp.Or(o.url, data[controller.KeyConsoleURL]), "/")
	o.clientID = cmp.Or(o.clientID, data[controller.KeyConsoleClientID], defaultConsoleClient)
	o.adminGroup = cmp.Or(o.adminGroup, data[controller.KeyConsoleAdminGroup])
}

func consoleInstallFlags(name, usage string) (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	kindName := flags.String("kind-cluster", "kurnik", "name of the local kind cluster")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), usage+"\n")
		flags.PrintDefaults()
	}
	return flags, kindName
}

// runConsoleInstall is kurnik console install: the console alone, into an
// installation that has none yet, or again with other options.
func runConsoleInstall(args []string) error {
	o := consoleInstall{}
	flags, kindName := consoleInstallFlags("console install",
		`Usage: kurnik console install --console-url https://HOST:PORT [options]

Installs or updates the web console in the management cluster, as kurnik init
does with the same options. Tenants' owners open it in a browser and sign in with
the installation's identity provider, without a kubeconfig. The API server of the
management cluster restarts when it learns of the provider, which takes a minute.
See docs/console.md.
`)
	o.flags(flags)
	load := flags.Bool("load-images", false, "load --console-image from the local Docker into kind (development)")
	if err := flags.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if err := o.validate(); err != nil {
		return err
	}
	if err := needTools("docker", "kind", "kubectl"); err != nil {
		return err
	}
	k := kindCluster(*kindName)
	if err := k.mustExist(); err != nil {
		return err
	}
	if *load {
		if err := run("kind", "load", "docker-image", flagName, *kindName, o.image); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp("", "kurnik-console-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.CopyFS(dir, kurnik.Manifests); err != nil {
		return err
	}
	return o.install(k, dir)
}

// runConsoleUninstall is kurnik console uninstall.
func runConsoleUninstall(args []string) error {
	flags, kindName := consoleInstallFlags("console uninstall", `Usage: kurnik console uninstall [options]

Removes the web console from the management cluster, whose API server then
accepts no tokens of the identity provider any more. The tenants' clusters keep
their sign-in.
`)
	if err := flags.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if err := needTools("docker", "kind", "kubectl"); err != nil {
		return err
	}
	k := kindCluster(*kindName)
	if err := k.mustExist(); err != nil {
		return err
	}
	step("Sign-in to the management cluster")
	if err := k.setAuthentication(nil); err != nil {
		return err
	}
	step("Web console")
	if err := k.patchInstallation(map[string]any{controller.KeyConsoleURL: nil, controller.KeyConsoleClientID: nil,
		controller.KeyConsoleAdminGroup: nil}); err != nil {
		return err
	}
	for _, o := range [][]string{{"namespace", consoleNS}, {"clusterrolebinding", consoleAdminBinding},
		{"clusterrole", "kurnik:console-admin"}} {
		if err := run("kubectl", flagContext, k.context(), "delete", o[0], o[1], "--ignore-not-found"); err != nil {
			return err
		}
	}
	fmt.Println("\nThe web console is removed. kurnik console still starts one for yourself.")
	return nil
}

// installAgain installs the console when an option or an earlier run asks for it.
func (o consoleInstall) installAgain(k kindCluster, dir string) error {
	data, err := installationData(k.context())
	if err != nil || !o.wanted(data) {
		return err
	}
	if err := o.install(k, dir); err != nil {
		return fmt.Errorf("the web console: %w; everything else is installed. Once it is fixed, run kurnik console "+
			"install with the --console-* options", err)
	}
	return nil
}

// wanted says whether the installation with this data is to have the console.
func (o consoleInstall) wanted(data map[string]string) bool {
	return o.given() || data[controller.KeyConsoleURL] != ""
}

// prepare refuses what kurnik init could not finish, before it writes anything.
// clustersClient is this run's --oidc-client-id, or empty.
func (o consoleInstall) prepare(k kindCluster, clustersClient string) error {
	if err := k.answers(3 * time.Minute); err != nil {
		return err
	}
	data, err := installationData(k.context())
	if err != nil || !o.wanted(data) {
		return err
	}
	if err := o.ownClient(data, clustersClient); err != nil {
		return err
	}
	return k.publishesConsole()
}

// answers waits until the API server answers. After a restart of the host, as
// in an upgrade of the appliance, it takes a while.
func (k kindCluster) answers(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		_, err := k.kubectl("--request-timeout=5s", "get", "--raw", "/readyz")
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the management cluster's API server does not answer after %s: %w", timeout, err)
		}
		time.Sleep(2 * time.Second)
	}
}

// ownClient refuses one client ID for the clusters and the console.
func (o consoleInstall) ownClient(data map[string]string, clustersClient string) error {
	o.fill(data)
	if o.clientID != cmp.Or(clustersClient, data[controller.KeyOIDCClientID]) {
		return nil
	}
	return fmt.Errorf("--oidc-client-id and --console-client-id are both %q; the web console needs a client of its own",
		o.clientID)
}

// install installs or updates the console from the manifests in dir. The API
// server accepts the provider's tokens last, when everything else is there.
func (o consoleInstall) install(k kindCluster, dir string) error {
	step("Web console")
	ctx := k.context()
	data, err := installationData(ctx)
	if err != nil {
		return err
	}
	if data["id"] == "" {
		return errors.New("kurnik is not installed here; run kurnik init first")
	}
	o.fill(data)
	if o.url == "" {
		return errors.New("--console-url is needed: the https:// address at which people open the console")
	}
	if data[controller.KeyOIDCIssuerURL] == "" {
		return errors.New("the console signs people in with the installation's identity provider, and there is none; " +
			"run kurnik init with --oidc-issuer-url and --oidc-client-id")
	}
	if err := o.certificateNames(k); err != nil {
		return err
	}
	if err := k.publishesConsole(); err != nil {
		return err
	}
	data[controller.KeyConsoleClientID] = o.clientID
	auth, err := controller.ConsoleAuthentication(data)
	if err != nil {
		return fmt.Errorf("%w; choose another with --console-client-id", err)
	}
	if err := k.clientIsFree(data[controller.KeyOIDCIssuerURL], o.clientID); err != nil {
		return err
	}
	if err := k.reachesProvider(data[controller.KeyOIDCIssuerURL], data[controller.KeyOIDCCA]); err != nil {
		return err
	}

	kubectl := func(args ...string) error { return run("kubectl", append([]string{flagContext, ctx}, args...)...) }
	if err := kubectl("apply", "--server-side", "-f", filepath.Join(dir, "config/console/namespace.yaml")); err != nil {
		return err
	}
	own, err := o.ownCertificate(k)
	if err != nil {
		return err
	}
	settings := consoleSettings(o.url, o.clientID, data)
	if err := apply(ctx, settings); err != nil {
		return err
	}
	if data[controller.KeyOIDCCA] == "" {
		if err := kubectl("-n", consoleNS, "delete", "configmap", consoleProviderCA, "--ignore-not-found"); err != nil {
			return err
		}
	}
	overlay, err := o.overlay(own, settings)
	if err != nil {
		return err
	}
	d := filepath.Join(dir, "console-overlay")
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(d, "kustomization.yaml"), overlay, 0o600); err != nil {
		return err
	}
	if err := kubectlUntilWebhooksAnswer(ctx, "apply", "--server-side", "-k", d); err != nil {
		return err
	}
	if err := o.bindAdmins(k); err != nil {
		return err
	}
	if err := kubectl("-n", consoleNS, "rollout", "status", "deploy/"+consoleName, "--timeout=5m"); err != nil {
		return err
	}
	// The operator binds the tenants' owners by their names at the provider.
	keys := map[string]any{controller.KeyConsoleURL: o.url, controller.KeyConsoleClientID: o.clientID}
	keys[controller.KeyConsoleAdminGroup] = nil
	if o.adminGroup != "" && o.adminGroup != consoleNone {
		keys[controller.KeyConsoleAdminGroup] = o.adminGroup
	}
	if err := k.patchInstallation(keys); err != nil {
		return err
	}
	if err := k.setAuthentication(auth); err != nil {
		return err
	}
	fmt.Printf("  The web console is at %s. The provider must have the public client %q with the redirect address\n"+
		"  %s\n", o.url, o.clientID, o.url+consoleCallback)
	if !own {
		fmt.Printf("  Its certificate is from a CA that browsers do not know until you give it to them:\n"+
			"  kubectl --context %s -n %s get secret kurnik-console-ca -o jsonpath='{.data.ca\\.crt}' | base64 -d\n",
			ctx, consoleNS)
	}
	return nil
}

// certificateNames refuses a certificate of the administrator's, from this run
// or an earlier one, for another address.
func (o consoleInstall) certificateNames(k kindCluster) error {
	host, err := consoleAddress(o.url)
	if err != nil || o.certFile == consoleNone {
		return err
	}
	var chain []byte
	if o.certFile != "" {
		chain, err = os.ReadFile(o.certFile)
	} else {
		var out string
		out, err = k.kubectl("-n", consoleNS, "get", "secret", consoleOwnTLS, "--ignore-not-found",
			"-o", `go-template={{index .data "tls.crt" | base64decode}}`)
		chain = []byte(out)
	}
	if err != nil {
		return err
	}
	block, _ := pem.Decode(chain)
	if block == nil {
		return nil // none, and kurnik makes one
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("the console's certificate: %w", err)
	}
	if err := leaf.VerifyHostname(host); err != nil {
		return fmt.Errorf("the console's certificate from --console-cert-file is not for --console-url %s: %w; give the "+
			"right one, or --console-cert-file none for one that kurnik makes", o.url, err)
	}
	return nil
}

// ownCertificate stores the administrator's certificate, if this run brings
// one, and tells whether the console has one, from this run or an earlier one.
func (o consoleInstall) ownCertificate(k kindCluster) (bool, error) {
	if o.certFile == consoleNone {
		_, err := k.kubectl("-n", consoleNS, "delete", "secret", consoleOwnTLS, "--ignore-not-found")
		return false, err
	}
	if o.certFile == "" {
		out, err := k.kubectl("-n", consoleNS, "get", "secret", consoleOwnTLS, "--ignore-not-found", "-o", "name")
		return strings.TrimSpace(out) != "", err
	}
	crt, err := os.ReadFile(o.certFile)
	if err != nil {
		return false, err
	}
	key, err := os.ReadFile(o.keyFile)
	if err != nil {
		return false, err
	}
	s, err := yaml.Marshal(map[string]any{keyAPIVersion: "v1", keyKind: kindSecret, "type": "kubernetes.io/tls",
		keyMetadata:   map[string]any{keyName: consoleOwnTLS, keyNamespace: consoleNS},
		keyStringData: map[string]any{"tls.crt": string(crt), "tls.key": string(key)}})
	if err != nil {
		return false, err
	}
	return true, apply(k.context(), s)
}

// consoleSettings are the ConfigMaps the console reads: Headlamp's own names
// for the provider's settings, and the provider's CA when it has its own.
func consoleSettings(address, clientID string, data map[string]string) []byte {
	scopes := strings.Fields(cmp.Or(data[controller.KeyOIDCScopes], controller.DefaultOIDCScopes))
	env := map[string]string{
		"HEADLAMP_CONFIG_OIDC_IDP_ISSUER_URL": data[controller.KeyOIDCIssuerURL],
		"HEADLAMP_CONFIG_OIDC_CLIENT_ID":      clientID,
		"HEADLAMP_CONFIG_OIDC_SCOPES":         strings.Join(scopes, ","),
		"HEADLAMP_CONFIG_OIDC_CALLBACK_URL":   address + consoleCallback,
	}
	configMap := func(name string, data map[string]string) []byte {
		b, _ := yaml.Marshal(map[string]any{keyAPIVersion: "v1", keyKind: "ConfigMap",
			keyMetadata: map[string]any{keyName: name, keyNamespace: consoleNS}, keyData: data})
		return b
	}
	ca := data[controller.KeyOIDCCA]
	if ca == "" {
		return configMap(consoleName, env)
	}
	env["HEADLAMP_CONFIG_OIDC_CA_FILE"] = "/provider/ca.crt"
	return append(append(configMap(consoleName, env), "---\n"...),
		configMap(consoleProviderCA, map[string]string{"ca.crt": ca})...)
}

// overlay is the kustomization of the console: its image, its address in the
// certificate, and a hash of its settings, which it reads only at start.
func (o consoleInstall) overlay(ownCertificate bool, settings []byte) ([]byte, error) {
	host, err := consoleAddress(o.url)
	if err != nil {
		return nil, err
	}
	repo, tag := imageRef(o.image)
	sum := sha256.Sum256(settings)
	pod := []any{map[string]any{patchOp: patchAdd, patchPath: "/spec/template/metadata/annotations",
		patchValue: map[string]any{"kurnik.run/console-settings": hex.EncodeToString(sum[:])}}}
	if ownCertificate {
		pod = append(pod, map[string]any{patchOp: "replace", patchPath: "/spec/template/spec/volumes/0/secret/secretName",
			patchValue: consoleOwnTLS})
	}
	name := map[string]any{patchOp: patchAdd, patchPath: "/spec/dnsNames/-", patchValue: host}
	if net.ParseIP(host) != nil {
		name = map[string]any{patchOp: patchAdd, patchPath: "/spec/ipAddresses", patchValue: []any{host}}
	}
	patch := func(kind string, ops ...any) map[string]any {
		b, _ := json.Marshal(ops)
		return map[string]any{keyTarget: map[string]any{keyKind: kind, keyName: consoleName}, keyPatch: string(b)}
	}
	return yaml.Marshal(map[string]any{
		keyResources: []any{"../config/console"},
		keyImages:    []any{map[string]any{keyName: "kurnik-console", "newName": repo, "newTag": tag}},
		"patches":    []any{patch("Deployment", pod...), patch("Certificate", name)},
	})
}

// bindAdmins gives the administrators' group its role, and takes it from the
// group of an earlier run.
func (o consoleInstall) bindAdmins(k kindCluster) error {
	if o.adminGroup == "" || o.adminGroup == consoleNone {
		_, err := k.kubectl("delete", "clusterrolebinding", consoleAdminBinding, "--ignore-not-found")
		return err
	}
	b, err := yaml.Marshal(map[string]any{keyAPIVersion: "rbac.authorization.k8s.io/v1", keyKind: "ClusterRoleBinding",
		keyMetadata: map[string]any{keyName: consoleAdminBinding},
		"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", keyKind: "ClusterRole",
			keyName: "kurnik:console-admin"},
		"subjects": []any{map[string]any{"apiGroup": "rbac.authorization.k8s.io", keyKind: "Group",
			keyName: controller.OIDCPrefix + o.adminGroup}}})
	if err != nil {
		return err
	}
	return apply(k.context(), b)
}

// publishesConsole refuses a kind cluster made before kurnik published the
// console's port.
func (k kindCluster) publishesConsole() error {
	ports, err := k.publishedPorts()
	if err != nil {
		return err
	}
	if _, ok := ports[strconv.Itoa(consoleNodePort)+"/tcp"]; !ok {
		return fmt.Errorf("the kind cluster %q was made without the web console's port (%d), and kind cannot add it later. "+
			"Make it again from a backup, as docs/console.md says under \"An installation from before\", and run this again",
			string(k), consoleNodePort)
	}
	return nil
}

// clientIsFree refuses the client ID of a tenant or of a cluster: a token for a
// cluster is good only there, and one for the console only here.
func (k kindCluster) clientIsFree(issuer, clientID string) error {
	out, err := k.kubectl("get", "tenants.kurnik.run", "-o", "json")
	if err != nil {
		return err
	}
	var tenants kurnikv1.TenantList
	if err := json.Unmarshal([]byte(out), &tenants); err != nil {
		return fmt.Errorf("reading the tenants: %w", err)
	}
	for _, t := range tenants.Items {
		if t.Spec.OIDCClientID == clientID {
			return fmt.Errorf("client ID %q is the oidcClientID of tenant %s; the console needs one of its own, "+
				"choose another with --console-client-id", clientID, t.Name)
		}
	}
	out, err = k.kubectl("get", "clusters.cluster.x-k8s.io", "-A", "-o", "json")
	if err != nil {
		return err
	}
	name, err := clusterWithClient([]byte(out), issuer, clientID)
	if err != nil {
		return err
	}
	if name != "" {
		return fmt.Errorf("client ID %q is the one of cluster %s; the console needs one of its own, "+
			"choose another with --console-client-id", clientID, name)
	}
	return nil
}

// clusterWithClient names a cluster of the list (JSON) whose variable oidc has
// the client ID at the issuer, or "".
func clusterWithClient(list []byte, issuer, clientID string) (string, error) {
	var l struct {
		Items []struct {
			Metadata struct{ Namespace, Name string } `json:"metadata"`
			Spec     struct {
				Topology struct {
					Variables []struct {
						Name  string          `json:"name"`
						Value json.RawMessage `json:"value"`
					} `json:"variables"`
				} `json:"topology"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(list, &l); err != nil {
		return "", fmt.Errorf("reading the clusters: %w", err)
	}
	for _, c := range l.Items {
		for _, v := range c.Spec.Topology.Variables {
			var o struct{ IssuerURL, ClientID string }
			if v.Name != controller.VariableOIDC || json.Unmarshal(v.Value, &o) != nil {
				continue
			}
			if o.IssuerURL == issuer && o.ClientID == clientID {
				return c.Metadata.Namespace + "/" + c.Metadata.Name, nil
			}
		}
	}
	return "", nil
}

// patchInstallation sets keys of the installation ConfigMap; nil removes one.
// kurnik init's own apply does not name them, so it leaves them alone.
func (k kindCluster) patchInstallation(keys map[string]any) error {
	b, err := json.Marshal(map[string]any{keyData: keys})
	if err != nil {
		return err
	}
	_, err = k.kubectl("-n", "kurnik-system", "patch", "configmap", "kurnik-installation", "--type=merge", "-p", string(b))
	return err
}

// signInRestored makes a restored management cluster accept the provider's
// tokens again: that is a file of its node, which is new.
func (k kindCluster) signInRestored() error {
	data, err := installationData(k.context())
	if err != nil || data[controller.KeyConsoleURL] == "" {
		return err
	}
	step("Sign-in to the web console")
	auth, err := controller.ConsoleAuthentication(data)
	if err != nil {
		return err
	}
	return k.setAuthentication(auth)
}

// signInWait is how long the API server may take to come back.
var signInWait = 4 * time.Minute
