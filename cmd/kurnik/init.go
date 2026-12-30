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
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik"
	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// Versions installed by init. Pinned: an upgrade is a kurnik release.
var providers = []string{
	"--core", "cluster-api:v1.15.0",
	"--bootstrap", "kubeadm:v1.15.0",
	"--control-plane", "kubeadm:v1.15.0",
	"--infrastructure", "proxmox:v0.9.2",
	"--ipam", "in-cluster:v1.1.1",
	"--addon", "helm:v0.6.6",
}

// imageCAPMOX is clusterctl's name for the Proxmox provider.
const imageCAPMOX = "infrastructure-proxmox"

// providerImages are the images of the providers above, by clusterctl's name
// for the component. clusterctl installs them by tag alone; the digest pins
// them. Upstream's CAPMOX is used without --capmox-image only.
var providerImages = map[string]string{
	"cluster-api": "registry.k8s.io/cluster-api/cluster-api-controller:v1.15.0" +
		"@sha256:7cc145bbe00821bee6a710e29289bedf8f0dc567d2a2f4b57cc292bd81f181db",
	"bootstrap-kubeadm": "registry.k8s.io/cluster-api/kubeadm-bootstrap-controller:v1.15.0" +
		"@sha256:e8c30db6bb4d097a6be3fe22020205ff6d57b96576ce16038a6eb1a4c20675a3",
	"control-plane-kubeadm": "registry.k8s.io/cluster-api/kubeadm-control-plane-controller:v1.15.0" +
		"@sha256:3d3626bbe5c23949638bb5698bf391e39a014057441e0421ee8102dc9f3b2349",
	imageCAPMOX: "ghcr.io/ionos-cloud/cluster-api-provider-proxmox:v0.9.2" +
		"@sha256:682df819bb9a3b42eb12b784e47a29044555cc4d98178c71e220d97a84183252",
	"ipam-in-cluster": "registry.k8s.io/capi-ipam-ic/cluster-api-ipam-in-cluster-controller:v1.1.1" +
		"@sha256:49a4cc0c5d7cd8deef20105e71ce168407ddcaab612f5819947163bd4b66ff0b",
	"addon-helm": "registry.k8s.io/cluster-api-helm/cluster-api-helm-controller:v0.6.6" +
		"@sha256:7723bae58324592304fea89fd6f46e4252dd9fe3b91a03ea9392819e87fe4164",
}

const (
	flagContext = "--context"
	flagName    = "--name"
	schemeHTTPS = "https"
	keyName     = "name"
)

type initOptions struct {
	environment   string
	tokenFile     string
	kindName      string
	kindImage     string
	operatorImage string
	capmoxImage   string
	loadImages    bool
	bootstrap     int
	platformToken string
	// newPlatformToken replaces the platform token even when it works.
	newPlatformToken bool
	oidc             oidcOptions
	monitoring       monitoringOptions
	// hosted installs Kamaji for hosted control planes.
	hosted bool
	// allClassReleases puts back what kurnik class prune removed.
	allClassReleases bool
	hostedAddress    string
	console          consoleInstall
}

// oidcOptions is the identity provider workload clusters trust (console
// contract C7), stored in the installation ConfigMap.
type oidcOptions struct {
	issuerURL, clientID, usernameClaim, groupsClaim, caFile, scopes string
	maxTokenLifetime                                                time.Duration // 0 is the default
}

// data returns the installation ConfigMap keys, or an error for an
// incomplete setting.
func (o oidcOptions) data() (map[string]string, error) {
	if o.issuerURL == "" && o.clientID == "" {
		if o.usernameClaim != "" || o.groupsClaim != "" || o.caFile != "" || o.scopes != "" ||
			o.maxTokenLifetime != 0 {
			return nil, errors.New("the --oidc-* options need --oidc-issuer-url and --oidc-client-id")
		}
		return map[string]string{}, nil
	}
	if !strings.HasPrefix(o.issuerURL, "https://") || o.clientID == "" {
		return nil, errors.New("--oidc-issuer-url must be an https:// URL, and --oidc-client-id is needed with it")
	}
	d := map[string]string{"oidcIssuerURL": o.issuerURL, "oidcClientID": o.clientID}
	if o.maxTokenLifetime != 0 {
		minutes := int64(o.maxTokenLifetime / time.Minute)
		if o.maxTokenLifetime%time.Minute != 0 || minutes < controller.MinTokenLifetimeMinutes ||
			minutes > controller.MaxTokenLifetimeMinutes {
			return nil, fmt.Errorf("--oidc-max-token-lifetime %s: it must be whole minutes, from 5m to 24h", o.maxTokenLifetime)
		}
		d[controller.KeyOIDCMaxLifetime] = strconv.FormatInt(minutes, 10)
	}
	if o.scopes != "" {
		d[controller.KeyOIDCScopes] = strings.Join(strings.Fields(strings.ReplaceAll(o.scopes, ",", " ")), " ")
	}
	if o.usernameClaim != "" {
		d["oidcUsernameClaim"] = o.usernameClaim
	}
	if o.groupsClaim != "" {
		d["oidcGroupsClaim"] = o.groupsClaim
	}
	if o.caFile != "" {
		b, err := os.ReadFile(o.caFile)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(string(b), "-----BEGIN CERTIFICATE-----") {
			return nil, fmt.Errorf("%s holds no PEM certificate", o.caFile)
		}
		d["oidcCA"] = string(b)
	}
	return d, nil
}

func runInit(args []string) error {
	o, help, err := parseInit(args)
	if help || err != nil {
		return err
	}
	return o.run()
}

// parseInit reads and checks init's options; help is true after -h.
func parseInit(args []string) (initOptions, bool, error) {
	o := initOptions{}
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.StringVar(&o.environment, "environment", "",
		"file with the ProxmoxEnvironment to create (required)")
	flags.StringVar(&o.tokenFile, "token-file", "",
		"file with the platform's Proxmox API token, one line: user@realm!name=secret, or - for standard input (required)")
	flags.StringVar(&o.kindName, "kind-cluster", "kurnik",
		"name of the local kind cluster; created when missing")
	flags.StringVar(&o.kindImage, "kind-node-image", os.Getenv("KIND_NODE_IMAGE"),
		"node image of the kind cluster when it is created (default: $KIND_NODE_IMAGE, else kind's own); "+
			"the appliance sets it to the image it ships")
	flags.StringVar(&o.operatorImage, "operator-image", "ghcr.io/michalmedvecky/kurnik-operator:"+version,
		"image of the tenant operator")
	flags.StringVar(&o.capmoxImage, "capmox-image", capmoxImage,
		"image of the Proxmox provider with the patches kurnik carries (see PATCHES.md)")
	flags.IntVar(&o.bootstrap, "bootstrap-storages", proxmox.DefaultBootstrapStorages,
		"bootstrap storages to make on Proxmox, one per tenant; a later run with a larger number adds more")
	flags.StringVar(&o.platformToken, "platform-token", platformNarrow,
		"which token the operator gets: narrow (a kurnik-<ID>-platform user that kurnik init makes, decision 0030) "+
			"or given (the --token-file token itself)")
	flags.BoolVar(&o.newPlatformToken, "new-platform-token", false,
		"make the platform user a new token even when its current one works, for example after a leak; "+
			"the old token stops working at once")
	flags.BoolVar(&o.loadImages, "load-images", false,
		"load --operator-image, --capmox-image and, with --console-url, --console-image from the local Docker into kind "+
			"(development)")
	flags.StringVar(&o.oidc.issuerURL, "oidc-issuer-url", "",
		"OpenID Connect issuer that workload clusters trust for sign-in (optional)")
	flags.StringVar(&o.oidc.clientID, "oidc-client-id", "", "client ID of the clusters at the issuer")
	flags.StringVar(&o.oidc.usernameClaim, "oidc-username-claim", "", "token claim with the user name (default email)")
	flags.StringVar(&o.oidc.groupsClaim, "oidc-groups-claim", "", "token claim with the groups (default groups)")
	flags.StringVar(&o.oidc.scopes, "oidc-scopes", "",
		"scopes a sign-in asks for next to openid, separated by commas (default \"email,groups\")")
	flags.DurationVar(&o.oidc.maxTokenLifetime, "oidc-max-token-lifetime", 0,
		"longest life of a sign-in token that new clusters accept, from 5m to 24h (default 24h)")
	flags.StringVar(&o.oidc.caFile, "oidc-ca-file", "",
		"PEM file with the CA of the issuer's TLS certificate, if it is not a public one")
	flags.BoolVar(&o.allClassReleases, "all-class-releases", false,
		"put back the class releases that kurnik class prune removed")
	flags.BoolVar(&o.hosted, "hosted", false,
		"install Kamaji and the class hosted-*, whose control planes run in the management cluster, and publish "+
			"their ports; a later run without it keeps them")
	flags.StringVar(&o.hostedAddress, "hosted-address", "", "IPv4 address of this host at which tenant networks reach "+
		"hosted API servers (default: the host of --monitoring-address)")
	o.monitoring.flags(flags)
	o.console.flags(flags)
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik init --environment FILE --token-file FILE [options]\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return o, errors.Is(err, flag.ErrHelp), ignoreHelp(err)
	}
	if o.bootstrap < 1 {
		return o, false, fmt.Errorf("--bootstrap-storages must be at least 1")
	}
	if o.platformToken != platformNarrow && o.platformToken != platformGiven {
		return o, false, fmt.Errorf("--platform-token must be %s or %s", platformNarrow, platformGiven)
	}
	if o.environment == "" || o.tokenFile == "" {
		flags.Usage()
		return o, false, errors.New("--environment and --token-file are required")
	}
	if o.capmoxImage != "" {
		if _, _, _, err := splitImage(o.capmoxImage); err != nil {
			return o, false, err
		}
	}
	if _, err := o.oidc.data(); err != nil {
		return o, false, err
	}
	if err := o.console.validate(); err != nil {
		return o, false, err
	}
	return o, false, o.monitoring.validate()
}

func ignoreHelp(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func (o initOptions) run() error {
	for _, tool := range []string{"docker", "kind", "kubectl", "clusterctl"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is not on PATH; install it first (docs/poc-quickstart.md lists what is needed)", tool)
		}
	}
	env, envName, err := readEnvironment(o.environment)
	if err != nil {
		return err
	}
	tokenID, secret, err := readToken(o.tokenFile)
	if err != nil {
		return err
	}

	step("Local management cluster (kind %q)", o.kindName)
	out, _ := output("kind", "get", "clusters")
	if !containsLine(out, o.kindName) {
		if err := createKind(o.kindName, o.kindImage, o.hosted); err != nil {
			return err
		}
	}
	ctx := "kind-" + o.kindName
	if err := errors.Join(o.prepareHosted(), o.console.prepare(kindCluster(o.kindName), o.oidc.clientID)); err != nil {
		return err
	}
	kubectl := func(args ...string) error { return run("kubectl", append([]string{flagContext, ctx}, args...)...) }
	if err := o.loadLocalImages(); err != nil {
		return err
	}

	step("Cluster API and the Proxmox provider")
	if installed, err := output("kubectl", flagContext, ctx,
		"get", "deploy", "-n", "capmox-system", "capmox-controller-manager",
		"-o", "jsonpath={.spec.template.spec.containers[?(@.name=='manager')].image}"); err == nil {
		fmt.Println("  already installed")
		// After a restart of the management cluster (an appliance reboot or
		// upgrade) the webhooks of cert-manager and the providers answer
		// only once their deployments are ready again.
		if err := waitProviders(kubectl); err != nil {
			return err
		}
		o.reportCapmoxImage(ctx, installed)
	} else {
		cfg, err := clusterctlConfig(o.capmoxImage)
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(cfg) }()
		args := make([]string, 0, 6+len(providers))
		args = append(args, "init", "--kubeconfig-context", ctx, "--config", cfg, "--wait-providers")
		cmd := exec.Command("clusterctl", append(args, providers...)...)
		// Decision 0019: the provider gets no global credentials, so every
		// cluster uses its tenant's token.
		cmd.Env = append(os.Environ(), "PROXMOX_URL=", "PROXMOX_TOKEN=", "PROXMOX_SECRET=", "CLUSTER_TOPOLOGY=true",
			ignitionVariable+"=true")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("clusterctl init: %w", err)
		}
	}
	if err := adjustProviders(ctx, kubectl); err != nil {
		return err
	}

	step("Tenant operator")
	dir, err := os.MkdirTemp("", "kurnik-init-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.CopyFS(dir, kurnik.Manifests); err != nil {
		return err
	}
	repo, tag, _ := strings.Cut(o.operatorImage, ":")
	// The volume guard runs from the operator's image.
	overlay := fmt.Sprintf("resources: [config/default]\n"+
		"images:\n- name: controller\n  newName: %s\n  newTag: %q\n"+
		"patches:\n- target: {kind: Deployment, name: kurnik-controller-manager}\n  patch: |-\n"+
		"    - op: add\n      path: /spec/template/spec/containers/0/args/-\n      value: %q\n",
		repo, tag, "--volume-guard-image="+o.operatorImage)
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(overlay), 0o600); err != nil {
		return err
	}
	// cert-manager's webhook validates the operator's Certificate; right
	// after the management cluster restarts it may refuse for a while even
	// though its deployment reports Available.
	if err := kubectlUntilWebhooksAnswer(ctx, "apply", "--server-side", "-k", dir); err != nil {
		return err
	}
	if err := kubectl("-n", "kurnik-system", "rollout", "status",
		"deploy/kurnik-controller-manager", "--timeout=3m"); err != nil {
		return err
	}

	id, err := installationID(ctx)
	if err != nil {
		return err
	}
	step("Installation, platform token and ProxmoxEnvironment %q", envName)
	tokenSecret := envName + "-platform-token"
	if err := o.applyInstallation(ctx, id); err != nil {
		return err
	}
	// After the ID is saved: a run that fails here keeps the ID next time.
	if err := o.proxmoxAndToken(ctx, env, id, tokenSecret, tokenID, secret); err != nil {
		return err
	}
	spec, _ := env["spec"].(map[string]any)
	spec["credentialsRef"] = map[string]any{keyName: tokenSecret}
	b, err := yaml.Marshal(env)
	if err != nil {
		return err
	}
	if err := apply(ctx, b); err != nil {
		return err
	}

	if o.hosted {
		if err := installHosted(ctx, dir, kubectl); err != nil {
			return fmt.Errorf("hosted control planes: %w; run kurnik init again once it is fixed", err)
		}
	}

	step("Cluster classes and add-on sets")
	if err := o.installClasses(ctx, dir); err != nil {
		return err
	}

	if err := o.monitoring.install(ctx, dir, o.operatorImage); err != nil {
		return fmt.Errorf("managed monitoring: %w; run kurnik init again once it is fixed, or with --monitoring=false", err)
	}

	step("Waiting for ProxmoxEnvironment %q to reach Proxmox", envName)
	if err := kubectl("wait", "proxmoxenvironment/"+envName, "--for=condition=Ready", "--timeout=2m"); err != nil {
		_ = kubectl("get", "proxmoxenvironment", envName, "-o",
			"jsonpath={range .status.conditions[*]}{.type}: {.message}{\"\\n\"}{end}")
		return fmt.Errorf("the environment did not become ready; the message above says why")
	}
	// Last: it restarts the management cluster's API server.
	if err := o.console.installAgain(kindCluster(o.kindName), dir); err != nil {
		return err
	}
	fmt.Printf(`
kurnik is installed (installation %s). Next:
  kubectl --context %s apply -f tenant.yaml     # a Tenant in environment %q
  kubectl --context %s apply -f cluster.yaml    # a Cluster in the tenant's namespace
`, id, ctx, envName, ctx)
	return nil
}

// loadLocalImages loads the images of --load-images into the kind cluster.
func (o initOptions) loadLocalImages() error {
	if !o.loadImages {
		return nil
	}
	images := []string{o.operatorImage, o.capmoxImage}
	if o.console.given() {
		images = append(images, o.console.image)
	}
	for _, img := range images {
		if img != "" {
			if err := loadImage(o.kindName, img); err != nil {
				return err
			}
		}
	}
	return nil
}

// loadImage loads an image of the local Docker into a kind cluster. In the
// appliance a load was cut off now and then ("short read: ... unexpected EOF",
// cause unknown), so it tries again after any failure: each try saves the image
// anew.
func loadImage(kindName, image string) error {
	const tries = 3
	for i := 1; ; i++ {
		err := run("kind", "load", "docker-image", flagName, kindName, image)
		if err == nil {
			return nil
		}
		if i == tries {
			return fmt.Errorf("loading an image into kind failed %d times: %w", tries, err)
		}
		fmt.Printf("  loading %s failed, trying again in %s (%d of %d)\n", image, loadRetryWait, i+1, tries)
		time.Sleep(loadRetryWait)
	}
}

// loadRetryWait is a variable for the tests.
var loadRetryWait = 5 * time.Second

// ensureProxmoxInstallation makes the installation's roles, component
// groups and parent pool on Proxmox (decision 0030, points 1, 5 and 6).
// With mode narrow it also makes the platform user, its ACLs and its token
// (decision 0030) and returns that token for the operator; stored is the
// token the operator has now, kept when it is the platform token and works.
// former are storages that the environment no longer has but tenants still have
// volumes on: the platform user keeps its grants there.
func ensureProxmoxInstallation(env map[string]any, envFile, id, tokenID, secret string, bootstrap int,
	mode string, newToken bool, former []string, stored func() (string, string)) (string, string, error) {
	ep, err := endpointOf(env, envFile)
	if err != nil {
		return "", "", err
	}
	if strings.HasPrefix(strings.ToLower(ep.url), "http://") {
		return "", "", fmt.Errorf("%s: spec.endpoint.urls has %s, which would send the tokens unencrypted; "+
			"use https://", envFile, ep.url)
	}
	if ep.insecure && ep.ca == "" {
		fmt.Fprintf(os.Stderr, "  warning: %s sets insecureSkipVerify, so nothing checks that %s is your Proxmox: whoever "+
			"controls the network in between can take the tokens, the one in --token-file included. Set "+
			"spec.endpoint.caBundle to the content of /etc/pve/pve-root-ca.pem of a node, or to the CA of the "+
			"certificate you gave Proxmox, instead.\n", envFile, ep.url)
	}
	px, err := proxmox.NewClient(ep.url, tokenID, secret, []byte(ep.ca), ep.insecure, nil)
	if err != nil {
		return "", "", err
	}
	prefix := "kurnik-" + id + "-"
	fmt.Println("  roles, groups, their grants and parent pool on Proxmox")
	spec, _ := env["spec"].(map[string]any)
	storages := strings_(spec["storage"])
	zone, templatePool := "", ""
	if n, ok := spec["network"].(map[string]any); ok {
		zone, _ = n["zone"].(string)
	}
	templatePool, _ = spec["templatePool"].(string)
	px.Guard = &proxmox.Guard{Prefix: prefix, SharedStorage: append(slices.Clone(storages), former...),
		Zone: zone, TemplatePool: templatePool,
		Install: true}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := px.EnsureInstallation(ctx, prefix, storages); err != nil {
		return "", "", fmt.Errorf("could not create the installation's roles, groups, group grants and pool on %s "+
			"with the token in --token-file: %w\nCheck spec.endpoint (URL, caBundle) in %s and that the token has "+
			"Administrator on / "+
			"(docs/poc-quickstart.md), then run kurnik init again; installation %s is kept", ep.url, err, envFile, id)
	}
	fmt.Printf("  roles %s*, groups %scapmox, -csi, -ccm with their grants on /, /nodes and storages %s, and pool %s\n",
		prefix, prefix, strings.Join(storages, ", "), proxmox.ParentPool(prefix))
	root, _ := spec["bootstrapStorageRoot"].(string)
	if root == "" {
		root = "/var/lib/vz/kurnik"
	}
	if err := px.EnsureBootstrapStorages(ctx, prefix, root, strings_(spec["nodes"]), bootstrap); err != nil {
		return "", "", fmt.Errorf("could not create the installation's bootstrap storages on %s: %w; run kurnik init again "+
			"once it is fixed; installation %s is kept", ep.url, err, id)
	}
	fmt.Printf("  bootstrap storages %s to %s under %s\n", proxmox.SharedBootstrapStorage(prefix, 1),
		proxmox.SharedBootstrapStorage(prefix, bootstrap), root)
	if mode == platformNarrow {
		// A tenant whose Kubernetes status was lost is found here.
		legacy, err := px.LegacyObjects(ctx, prefix)
		if err != nil {
			return "", "", err
		}
		if len(legacy) > 0 {
			fmt.Printf("  Proxmox holds %s from before the narrow platform token, which cannot reach them; the "+
				"operator keeps the token from --token-file until those tenants are made again, or, if no tenant "+
				"uses them any more, until you delete them on Proxmox; then run kurnik init again (decision 0030)\n",
				strings.Join(legacy, ", "))
			mode = platformGiven
		}
	}
	if mode != platformNarrow {
		if newToken {
			fmt.Println("  --new-platform-token does nothing: the operator does not use the platform token")
		}
		fmt.Println("  the operator uses the token from --token-file")
		return tokenID, secret, nil
	}
	if n, err := px.RemoveEarlyComponentGrants(ctx, prefix); err != nil {
		return "", "", fmt.Errorf("could not remove component users' direct grants, which they now hold "+
			"through groups: %w; run kurnik init again once it is fixed", err)
	} else if n > 0 {
		fmt.Printf("  removed %d direct grants of component users, held through their groups now\n", n)
	}
	ids, err := px.StorageIDs(ctx)
	if err != nil {
		return "", "", err
	}
	scope := proxmox.PlatformScope{Zone: zone, TemplatePool: templatePool,
		Storages:  append(slices.Clone(storages), former...),
		Bootstrap: proxmox.SharedBootstrapStorages(prefix, ids)}
	if err := px.EnsurePlatformUser(ctx, prefix, scope); err != nil {
		return "", "", fmt.Errorf("could not make the platform user %s and its grants on %s: %w; run kurnik init "+
			"again once it is fixed; installation %s is kept", proxmox.PlatformUser(prefix), ep.url, err, id)
	}
	if sid, ssec := stored(); !newToken && sid == proxmox.PlatformTokenID(prefix) && ssec != "" {
		if check, err := proxmox.NewClient(ep.url, sid, ssec, []byte(ep.ca), ep.insecure, nil); err == nil &&
			check.Get(ctx, "/version", nil, nil) == nil {
			fmt.Printf("  platform user %s with its grants; the operator keeps its token\n", proxmox.PlatformUser(prefix))
			return sid, ssec, nil
		}
	}
	pid, psec, err := px.PlatformToken(ctx, prefix)
	if err != nil {
		return "", "", fmt.Errorf("could not make the platform token %s: %w", proxmox.PlatformTokenID(prefix), err)
	}
	fmt.Printf("  platform user %s with its grants and a new token %s for the operator; the token from "+
		"--token-file is not kept\n", proxmox.PlatformUser(prefix), pid)
	return pid, psec, nil
}

// createKind creates the kind cluster, with the given node image or kind's
// default when it is empty. It publishes the monitoring gateway's port on
// this host, also when monitoring comes later.
func createKind(name, image string, hosted bool) error {
	cfg, err := os.CreateTemp("", "kind-*.yaml")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(cfg.Name()) }()
	if _, err := cfg.Write(kindConfig(hosted)); err != nil {
		return err
	}
	_ = cfg.Close()
	return run("kind", kindCreateArgs(name, image, cfg.Name())...)
}

// kindCreateArgs are the arguments of kind create cluster.
func kindCreateArgs(name, image, config string) []string {
	args := []string{"create", "cluster", flagName, name, "--wait", "2m", "--config", config}
	if image != "" {
		args = append(args, "--image", image)
	}
	return args
}

// installClasses applies the class releases but those that kurnik class prune
// removed.
func (o initOptions) installClasses(ctx, dir string) error {
	installation, err := installationData(ctx)
	if err != nil {
		return err
	}
	removed := strings.Fields(installation[removedReleases])
	if len(removed) > 0 {
		fmt.Printf("  Left out, removed by kurnik class prune: %s (--all-class-releases puts them back)\n",
			strings.Join(removed, ", "))
	}
	kubectl := func(args ...string) error { return kubectlUntilWebhooksAnswer(ctx, args...) }
	return applyClasses(kubectl, dir, o.hosted, removed)
}

// applyClasses applies the add-on sets, then the cluster classes, unpacked
// in dir. Add-on sets go first: a class release whose add-ons are missing
// would give new clusters nodes that wait for them. A file that fails does
// not stop the others; every failure is reported at the end. A class
// release is never changed once released (decision 0033): Cluster API
// refuses changes to its templates, so a failure here usually means a
// released file was edited. The releases that kurnik class prune removed are
// left out.
func applyClasses(kubectl func(...string) error, dir string, hosted bool, removed []string) error {
	var failed []error
	for _, root := range []string{"addons", "classes"} {
		err := fs.WalkDir(kurnik.Manifests, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".yaml") {
				return err
			}
			if !hosted && strings.Contains(p, "/hosted") {
				return nil // its templates need Kamaji's CRDs
			}
			release := strings.TrimSuffix(filepath.Base(p), ".yaml")
			if root == "addons" {
				release = filepath.Base(filepath.Dir(p))
			}
			if slices.Contains(removed, release) {
				return nil
			}
			if err := kubectl("apply", "-n", "kurnik-system", "-f", filepath.Join(dir, p)); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", p, err))
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of the cluster class and add-on files were not applied, the others were: %w; "+
			"run kurnik init again once the cause is fixed", len(failed), errors.Join(failed...))
	}
	return nil
}

// ignitionVariable makes clusterctl turn on the feature gate ignitionGate of
// the kubeadm providers, which Flatcar nodes need (decision 0036).
const (
	ignitionVariable = "EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION"
	ignitionGate     = "KubeadmBootstrapFormatIgnition"
)

// adjustProviders changes what clusterctl does not install as kurnik needs it.
func adjustProviders(ctx string, kubectl func(...string) error) error {
	if err := enableIgnition(ctx, kubectl); err != nil {
		return err
	}
	return patchCAPMOXCRDs(ctx)
}

// enableIgnition turns the gate on in an installation made before kurnik
// init did; it changes nothing where it is on.
func enableIgnition(ctx string, kubectl func(...string) error) error {
	for _, d := range [][2]string{
		{"capi-kubeadm-bootstrap-system", "capi-kubeadm-bootstrap-controller-manager"},
		{"capi-kubeadm-control-plane-system", "capi-kubeadm-control-plane-controller-manager"},
	} {
		out, err := output("kubectl", flagContext, ctx, "-n", d[0], "get", "deploy", d[1],
			"-o", "jsonpath={.spec.template.spec.containers[0].args}")
		if err != nil {
			return fmt.Errorf("reading deployment %s/%s: %w", d[0], d[1], err)
		}
		patch, err := ignitionPatch(out)
		if err != nil {
			return fmt.Errorf("deployment %s/%s: %w", d[0], d[1], err)
		}
		if patch == "" {
			continue
		}
		fmt.Printf("  turning on %s in %s\n", ignitionGate, d[1])
		if err := kubectl("-n", d[0], "patch", "deploy", d[1], "--type=json", "-p", patch); err != nil {
			return err
		}
		if err := kubectl("-n", d[0], "rollout", "status", "deploy/"+d[1], "--timeout=5m"); err != nil {
			return err
		}
	}
	return nil
}

// ignitionPatch is the JSON patch that turns the gate on in a manager's
// arguments (a JSON list), or "" when it is on.
func ignitionPatch(args string) (string, error) {
	var list []string
	if err := json.Unmarshal([]byte(args), &list); err != nil {
		return "", fmt.Errorf("arguments %q: %w", args, err)
	}
	for i, a := range list {
		if !strings.HasPrefix(a, "--feature-gates=") {
			continue
		}
		if strings.Contains(a, ignitionGate+"=true") {
			return "", nil
		}
		value := a + "," + ignitionGate + "=true"
		if strings.Contains(a, ignitionGate+"=false") {
			value = strings.Replace(a, ignitionGate+"=false", ignitionGate+"=true", 1)
		}
		// The test refuses the patch when the arguments changed meanwhile.
		return fmt.Sprintf(`[{"op":"test","path":"/spec/template/spec/containers/0/args/%[1]d","value":%[2]q},`+
			`{"op":"replace","path":"/spec/template/spec/containers/0/args/%[1]d","value":%[3]q}]`, i, a, value), nil
	}
	return "", errors.New("its manager has no --feature-gates argument to turn " + ignitionGate + " on in")
}

// waitProviders waits until cert-manager and the Cluster API providers
// that clusterctl installed are available.
func waitProviders(kubectl func(...string) error) error {
	fmt.Println("  waiting for cert-manager and the providers to be available")
	if err := kubectl("-n", "cert-manager", "wait", "deploy", "--all",
		"--for=condition=Available", "--timeout=5m"); err != nil {
		return fmt.Errorf("cert-manager is not available: %w; see why with kubectl get pods -n cert-manager, "+
			"then run kurnik init again once its deployments are Available", err)
	}
	if err := kubectl("wait", "deploy", "-A", "-l", "clusterctl.cluster.x-k8s.io",
		"--for=condition=Available", "--timeout=5m"); err != nil {
		return fmt.Errorf("the Cluster API providers are not available: %w; see which with "+
			"kubectl get deploy -A -l clusterctl.cluster.x-k8s.io, then run kurnik init again once they are Available", err)
	}
	return nil
}

// installationObjects is the installation ConfigMap. Without --oidc-*
// options it keeps the provider an earlier run set (prev), so running
// kurnik init again changes nothing; server-side apply would otherwise
// drop those keys.
func (o initOptions) installationObjects(id string, prev map[string]string) ([]byte, error) {
	data, err := o.oidc.data()
	if err != nil {
		return nil, err
	}
	if o.oidc.issuerURL == "" && prev["oidcIssuerURL"] != "" {
		for k, v := range prev {
			if strings.HasPrefix(k, "oidc") {
				data[k] = v
			}
		}
		fmt.Printf("  Keeping the OpenID Connect provider %s\n", prev["oidcIssuerURL"])
	}
	data["id"] = id
	// A forgotten option must not lengthen the life of a token.
	had := prev[controller.KeyOIDCMaxLifetime]
	if n, err := strconv.Atoi(had); err == nil && n >= controller.MinTokenLifetimeMinutes &&
		n <= controller.MaxTokenLifetimeMinutes && data[controller.KeyOIDCMaxLifetime] == "" &&
		data[controller.KeyOIDCIssuerURL] != "" {
		data[controller.KeyOIDCMaxLifetime] = had
		fmt.Printf("  Keeping the limit on a sign-in token's life, %s minutes; --oidc-max-token-lifetime changes it\n", had)
	}
	if removed := prev[removedReleases]; removed != "" {
		data[removedReleases] = removed
	}
	if err := o.hostedAddressData(data, prev); err != nil {
		return nil, err
	}
	installation, err := yaml.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "kurnik-installation", "namespace": "kurnik-system"}, keyData: data})
	if err != nil {
		return nil, err
	}
	return installation, nil
}

// applyInstallation writes the installation ConfigMap, keeping what an
// earlier run set and this one does not change.
func (o initOptions) applyInstallation(ctx, id string) error {
	prev, err := installationData(ctx)
	if err != nil {
		return err
	}
	if o.allClassReleases && prev[removedReleases] != "" {
		// Not with the apply below: kurnik class prune owns the key too, and an
		// apply that changes it is a conflict.
		if err := run("kubectl", flagContext, ctx, "-n", "kurnik-system", "patch", "configmap", "kurnik-installation",
			"--type=merge", "-p", `{"data":{"`+removedReleases+`":null}}`); err != nil {
			return err
		}
		delete(prev, removedReleases)
	}
	objs, err := o.installationObjects(id, prev)
	if err != nil {
		return err
	}
	return apply(ctx, objs)
}

// installationData reads the installation ConfigMap's data; empty when
// there is none yet.
func installationData(ctx string) (map[string]string, error) {
	out, err := output("kubectl", flagContext, ctx, "-n", "kurnik-system",
		"get", "configmap", "kurnik-installation", "--ignore-not-found", "-o", "jsonpath={.data}")
	if err != nil {
		return nil, fmt.Errorf("reading the installation ConfigMap: %w", err)
	}
	data := map[string]string{}
	if strings.TrimSpace(out) == "" {
		return data, nil
	}
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return nil, fmt.Errorf("reading the installation ConfigMap: %w", err)
	}
	return data, nil
}

// proxmoxAndToken makes the installation's objects on Proxmox and stores
// the token the operator gets.
func (o initOptions) proxmoxAndToken(ctx string, env map[string]any, id, tokenSecret, tokenID, secret string) error {
	mode, err := platformMode(ctx, o.platformToken)
	if err != nil {
		return err
	}
	tenants, err := output("kubectl", flagContext, ctx, "get", "tenants.kurnik.run", "-o", "json")
	if err != nil {
		return fmt.Errorf("listing tenants: %w", err)
	}
	former, err := formerStorages([]byte(tenants), env)
	if err != nil {
		return err
	}
	storeID, storeSecret, err := ensureProxmoxInstallation(env, o.environment, id, tokenID, secret, o.bootstrap,
		mode, o.newPlatformToken, former,
		func() (string, string) { return storedToken(ctx, tokenSecret) })
	if err != nil {
		return err
	}
	return apply(ctx, tokenSecretManifest(tokenSecret, storeID, storeSecret))
}

// tokenSecretManifest is the Secret with the operator's Proxmox token.
func tokenSecretManifest(name, tokenID, secret string) []byte {
	return fmt.Appendf(nil, `apiVersion: v1
kind: Secret
metadata: {name: %s, namespace: kurnik-system}
stringData: {token: %q, secret: %q}
`, name, tokenID, secret)
}

// storedToken reads the token the operator has now, or "" when there is
// none.
func storedToken(ctx, name string) (id, secret string) {
	read := func(key string) string {
		out, err := output("kubectl", flagContext, ctx, "-n", "kurnik-system", "get", "secret", name,
			"--ignore-not-found", "-o", "jsonpath={.data."+key+"}")
		if err != nil {
			return ""
		}
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
		if err != nil {
			return ""
		}
		return string(b)
	}
	return read("token"), read("secret")
}

const (
	platformNarrow = "narrow"
	platformGiven  = "given"
)

// platformMode is the token the operator gets. A tenant made before
// decision 0030 (a flat pool, or one user for all its tokens) is out of
// the narrow token's reach, so such an installation keeps the given token
// until those tenants are made again (product owner, 2026-12-18).
func platformMode(ctx, asked string) (string, error) {
	if asked != platformNarrow {
		return asked, nil
	}
	out, err := output("kubectl", flagContext, ctx, "get", "tenants.kurnik.run", "-o", "json")
	if err != nil {
		return "", fmt.Errorf("listing tenants: %w", err)
	}
	if old := legacyTenants([]byte(out)); len(old) > 0 {
		fmt.Printf("  tenants %s were made before the narrow platform token, which cannot reach them; the operator "+
			"keeps the token from --token-file until they are made again (decision 0030)\n", strings.Join(old, ", "))
		return platformGiven, nil
	}
	return platformNarrow, nil
}

// formerStorages are the storages on which the environment's tenants, given as
// a list in JSON, may still have volumes although env no longer names them.
func formerStorages(list []byte, env map[string]any) ([]string, error) {
	var l kurnikv1.TenantList
	if err := json.Unmarshal(list, &l); err != nil {
		return nil, fmt.Errorf("reading the tenants: %w", err)
	}
	md, _ := env["metadata"].(map[string]any)
	spec, _ := env["spec"].(map[string]any)
	now := strings_(spec["storage"])
	var out []string
	for i := range l.Items {
		if l.Items[i].Spec.EnvironmentName != md["name"] {
			continue
		}
		for _, s := range l.Items[i].Status.Proxmox.VolumeStorages {
			if !slices.Contains(now, s) && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// legacyTenants names the tenants of a tenant list (JSON) made before
// decision 0030: a flat pool, one user, or a bootstrap storage of its own
// (kurnik-<ID>-<tenant>-bs, before 0030 point 7), which the narrow token
// may not grant.
func legacyTenants(list []byte) []string {
	var l struct {
		Items []struct {
			Metadata struct{ Name string } `json:"metadata"`
			Status   struct {
				Proxmox struct{ Pool, User, BootstrapStorage string } `json:"proxmox"`
			} `json:"status"`
		} `json:"items"`
	}
	if json.Unmarshal(list, &l) != nil {
		return nil
	}
	var out []string
	for _, t := range l.Items {
		px := t.Status.Proxmox
		flat := px.Pool != "" && !strings.Contains(px.Pool, "/")
		if px.User != "" || flat || strings.HasSuffix(px.BootstrapStorage, "-bs") {
			out = append(out, t.Metadata.Name)
		}
	}
	return out
}

func readEnvironment(path string) (map[string]any, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var env map[string]any
	if err := yaml.Unmarshal(b, &env); err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	if env["kind"] != "ProxmoxEnvironment" {
		return nil, "", fmt.Errorf("%s must hold one ProxmoxEnvironment, found kind %v", path, env["kind"])
	}
	meta, _ := env["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	if _, ok := env["spec"].(map[string]any); !ok || name == "" {
		return nil, "", fmt.Errorf("%s: the ProxmoxEnvironment needs metadata.name and spec", path)
	}
	return env, name, nil
}

// readToken reads the token file; "-" reads one line from standard input,
// so a caller such as kurnik setup never writes the token to disk.
func readToken(path string) (string, string, error) {
	var b []byte
	var err error
	if path == "-" {
		var line string
		line, err = readTokenFrom(os.Stdin)
		b = []byte(line)
		path = "standard input"
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return "", "", err
	}
	id, secret, ok := strings.Cut(strings.TrimSpace(string(b)), "=")
	if !ok || !strings.Contains(id, "!") || secret == "" {
		return "", "", fmt.Errorf("%s must hold one line user@realm!tokenname=secret", path)
	}
	return id, secret, nil
}

// installationID keeps an existing ID, or makes a new one: five lower-case
// letters and digits, the prefix of every Proxmox object kurnik creates.
func installationID(ctx string) (string, error) {
	// --ignore-not-found prints nothing for a missing ConfigMap and still
	// fails on any other error: a new ID only when there is none, never
	// because the API did not answer (a new ID orphans every Proxmox object).
	out, err := output("kubectl", flagContext, ctx, "-n", "kurnik-system",
		"get", "configmap", "kurnik-installation", "--ignore-not-found", "-o", "jsonpath={.data.id}")
	if err != nil {
		return "", fmt.Errorf("reading the installation ID: %w", err)
	}
	if id := strings.TrimSpace(out); id != "" {
		if len(id) != 5 {
			return "", fmt.Errorf("installation ID %q in ConfigMap kurnik-system/kurnik-installation is not 5 characters", id)
		}
		return id, nil
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	for {
		b := make([]byte, 5)
		for i := range b {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
			if err != nil {
				return "", err
			}
			b[i] = alphabet[n.Int64()]
		}
		// "image": kurnik-image- is the prefix of kurnik image import's uploads.
		if string(b) != imageID {
			return string(b), nil
		}
	}
}

// clusterctlConfig writes the clusterctl configuration that has the providers
// run providerImages, and capmoxImage in the place of upstream's if given.
func clusterctlConfig(capmoxImage string) (string, error) {
	f, err := os.CreateTemp("", "clusterctl-*.yaml")
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	images := map[string]map[string]string{}
	for component, ref := range providerImages {
		digest := ""
		if component == imageCAPMOX && capmoxImage != "" {
			ref = capmoxImage
		} else {
			ref, digest, _ = strings.Cut(ref, "@")
		}
		repo, name, tag, err := splitImage(ref)
		if err != nil {
			return "", err
		}
		if digest != "" {
			// clusterctl puts the tag behind the name as it is.
			tag += "@" + digest
		}
		images[component] = map[string]string{"repository": repo, keyName: name, "tag": tag}
	}
	b, err := yaml.Marshal(map[string]any{keyImages: images})
	if err != nil {
		return "", err
	}
	if _, err := f.Write(b); err != nil {
		return "", err
	}
	return f.Name(), nil
}

// reportCapmoxImage says when the installed provider runs another image than
// --capmox-image: kurnik init does not change it.
func (o initOptions) reportCapmoxImage(ctx, installed string) {
	if o.capmoxImage == "" || sameImage(installed, o.capmoxImage) {
		return
	}
	fmt.Printf("  its image stays %s; to change it: "+
		"kubectl --context %s -n capmox-system set image deploy/capmox-controller-manager manager=%s\n",
		installed, ctx, o.capmoxImage)
}

// sameImage compares two references of --capmox-image's form.
func sameImage(a, b string) bool {
	ra, na, ta, erra := splitImage(a)
	rb, nb, tb, errb := splitImage(b)
	return erra == nil && errb == nil && ra == rb && na == nb && ta == tb
}

// splitImage splits an image reference into what clusterctl's image override
// takes: repository, name and tag. A name without a repository, such as a
// local image capmox:v1, is a Docker Hub library image, which is also where
// kind load puts it.
func splitImage(ref string) (repo, name, tag string, err error) {
	if ref == "" || strings.ContainsAny(ref, "@ \t") {
		return "", "", "", fmt.Errorf("--capmox-image %q is not an image reference "+
			"of the form [registry/path/]name:tag", ref)
	}
	path := ref
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		path, tag = ref[:i], ref[i+1:]
	}
	if tag == "" {
		return "", "", "", fmt.Errorf("--capmox-image %q needs a tag, such as %s:v0.9.2-kurnik.1",
			ref, path)
	}
	repo, name = "docker.io/library", path
	if i := strings.LastIndex(path, "/"); i >= 0 {
		repo, name = path[:i], path[i+1:]
	}
	if repo == "" || name == "" {
		return "", "", "", fmt.Errorf("--capmox-image %q is not an image reference "+
			"of the form [registry/path/]name:tag", ref)
	}
	return repo, name, tag, nil
}

func apply(ctx string, manifest []byte) error {
	cmd := exec.Command("kubectl", flagContext, ctx, "apply", "--server-side", "-f", "-")
	cmd.Stdin = bytes.NewReader(manifest)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// capmoxCRDPatches add to the provider's CRDs what kurnik's carried patches
// add to its API (PATCHES.md): clusterctl installs the CRDs of the upstream
// release.
var capmoxCRDPatches = map[string]string{
	"proxmoxmachines": "/spec/versions/1/schema/openAPIV3Schema/properties/spec/properties/network/" +
		"properties/networkDevices/items/properties/firewall",
	"proxmoxmachinetemplates": "/spec/versions/1/schema/openAPIV3Schema/properties/spec/properties/template/" +
		"properties/spec/properties/network/properties/networkDevices/items/properties/firewall",
}

// patchCAPMOXCRDs adds the firewall field of patch 0002 to the v1alpha2
// network devices.
func patchCAPMOXCRDs(ctx string) error {
	for crd, path := range capmoxCRDPatches {
		name := crd + ".infrastructure.cluster.x-k8s.io"
		v, err := output("kubectl", flagContext, ctx, "get", "crd", name, "-o", "jsonpath={.spec.versions[1].name}")
		if err != nil || strings.TrimSpace(v) != "v1alpha2" {
			return fmt.Errorf("CRD %s: version 1 is %q, not v1alpha2 (%v); "+
				"this kurnik expects the CAPMOX release in PATCHES.md", name, v, err)
		}
		patch := `[{"op":"add","path":"` + path + `","value":{"type":"boolean","description":` +
			`"firewall enables the Proxmox VE firewall on the network device (kurnik patch 0002)."}}]`
		if err := run("kubectl", flagContext, ctx, "patch", "crd", name, "--type=json", "-p", patch); err != nil {
			return err
		}
	}
	return nil
}

// webhookWait is how long kubectlUntilWebhooksAnswer waits for the
// operator's webhooks, trying every webhookRetry.
var webhookWait, webhookRetry = 2 * time.Minute, 5 * time.Second

// kubectlUntilWebhooksAnswer runs kubectl and, while the API server cannot
// call a webhook yet (the operator's are served some seconds after its
// rollout, once its certificate is mounted and the Service has endpoints),
// runs it again, for up to webhookWait. Any other error returns at once.
func kubectlUntilWebhooksAnswer(ctx string, args ...string) error {
	deadline := time.Now().Add(webhookWait)
	for {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command("kubectl", append([]string{flagContext, ctx}, args...)...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		webhook := strings.Contains(stderr.String(), "failed calling webhook")
		if err == nil || !webhook || time.Now().After(deadline) {
			_, _ = os.Stdout.Write(stdout.Bytes())
			_, _ = os.Stderr.Write(stderr.Bytes())
			switch {
			case err == nil:
				return nil
			case webhook:
				return fmt.Errorf("the API server could not call a webhook for %s (above); check that the "+
					"deployment serving it is ready (kurnik-controller-manager in kurnik-system, or cert-manager-webhook "+
					"in cert-manager) and its logs, then run kurnik init again", webhookWait)
			default:
				return fmt.Errorf("kubectl %s: %w", strings.Join(args, " "), err)
			}
		}
		fmt.Println("waiting for the webhooks to answer...")
		time.Sleep(webhookRetry)
	}
}

func step(format string, a ...any) {
	fmt.Printf("\n%s ▸ %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

func output(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return string(b), err
}

func containsLine(s, line string) bool {
	for l := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}
