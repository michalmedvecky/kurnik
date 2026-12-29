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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// Managed monitoring (decision 0031, contract dev-docs/contracts/monitoring.md):
// Grafana Mimir on an S3 object store, behind the monitoring gateway, in the
// namespace kurnik-monitoring. The bundled object store, SeaweedFS, is the
// default; an installation that runs its own S3 names it instead.
const (
	monitoringNS = "kurnik-monitoring"
	// gatewayNodePort is where tenant networks reach the gateway on the
	// management cluster's nodes (config/monitoring/gateway.yaml).
	gatewayNodePort = 30443
	bundledBucket   = "mimir"
	gatewayName     = "kurnik-monitoring-gateway"
	keyKind         = "kind"
	keyResources    = "resources"
	keyImages       = "images"
	kindSecret      = "Secret"
	keyTarget       = "target"
	keyPatch        = "patch"
	keyNamespace    = "namespace"
	keyStringData   = "stringData"
)

// Mimir's settings for its object store, in the Secret mimir-s3.
const (
	mimirEndpoint  = "MIMIR_S3_ENDPOINT"
	mimirBucket    = "MIMIR_S3_BUCKET"
	mimirRegion    = "MIMIR_S3_REGION"
	mimirAccessKey = "MIMIR_S3_ACCESS_KEY_ID"
	mimirSecretKey = "MIMIR_S3_SECRET_ACCESS_KEY"
	mimirInsecure  = "MIMIR_S3_INSECURE"
	// The CA of the store's certificate, and the path at which Mimir's pod has
	// it; both only for a store that needs one.
	mimirCA     = "MIMIR_S3_CA"
	mimirCAPath = "MIMIR_S3_CA_PATH"
	mimirCAFile = "/etc/mimir-s3/ca.crt"
)

// object is a namespaced object of the monitoring namespace in YAML.
func object(kind, name string, fields map[string]any) []byte {
	o := map[string]any{"apiVersion": "v1", keyKind: kind,
		"metadata": map[string]any{keyName: name, keyNamespace: monitoringNS}}
	maps.Copy(o, fields)
	b, _ := yaml.Marshal(o)
	return b
}

type monitoringOptions struct {
	enabled bool
	// keepSiteS3: an earlier run configured the site's object store, and
	// this one names none.
	keepSiteS3 bool
	// address is host[:port] at which tenant networks reach the gateway.
	address     string
	storageSize string
	// series is how many active series of all tenants together Mimir is
	// sized for; 0 until fill.
	series int
	s3     siteS3
	// backupRecipients is a file of age public keys that can open the backups
	// of clusters' etcd besides the operator.
	backupRecipients string
	alerts           alertOptions
}

// siteS3 is the installation's own object store; empty endpoint means the
// bundled one.
type siteS3 struct {
	endpoint, bucket, region, credentialsFile string
	// caFile holds the CA of the store's certificate, if the system does not
	// trust it.
	caFile   string
	insecure bool
}

func (o *monitoringOptions) flags(f *flag.FlagSet) {
	f.BoolVar(&o.enabled, "monitoring", true,
		"install managed monitoring (Mimir, its object store and the monitoring gateway)")
	f.StringVar(&o.address, "monitoring-address", "",
		fmt.Sprintf("host[:port] at which tenant networks reach the monitoring gateway, the management cluster's "+
			"address (port %d by default); without it clusters get no managed monitoring yet", gatewayNodePort))
	f.StringVar(&o.storageSize, "monitoring-storage-size", "20Gi", "size of the bundled object store's volume")
	f.IntVar(&o.series, "monitoring-series", 0, fmt.Sprintf("active series of all tenants together that Mimir is "+
		"sized for (docs/monitoring-sizing.md); default %d, or what an earlier run set", defaultSeries))
	f.StringVar(&o.s3.endpoint, "monitoring-s3-endpoint", "",
		"host[:port] of the installation's own S3 store, instead of the bundled one")
	f.StringVar(&o.s3.bucket, "monitoring-s3-bucket", "", "bucket in that store, for kurnik's metrics and backups only")
	f.StringVar(&o.s3.region, "monitoring-s3-region", "", "region of that store, if it needs one")
	f.StringVar(&o.s3.credentialsFile, "monitoring-s3-credentials-file", "",
		"file with one line access-key:secret-key for that bucket")
	f.StringVar(&o.s3.caFile, "monitoring-s3-ca-file", "",
		"PEM file with the CA that signed that store's certificate, if it is not a public one")
	f.BoolVar(&o.s3.insecure, "monitoring-s3-insecure", false, "talk to that store over plain HTTP")
	f.StringVar(&o.backupRecipients, "backup-recipients-file", "", "file with age public keys, one per line, whose "+
		"owners can open the backups of clusters' etcd besides this installation")
	o.alerts.flags(f)
}

// validate checks the options before anything is installed.
func (o monitoringOptions) validate() error {
	if o.backupRecipients != "" {
		if _, err := readRecipients(nil, []string{o.backupRecipients}); err != nil {
			return fmt.Errorf("--backup-recipients-file: %w", err)
		}
	}
	if err := o.alerts.validate(); err != nil {
		return err
	}
	if !o.enabled {
		if o.alerts.given() {
			return errors.New("the --alert-* options need managed monitoring, without --monitoring=false")
		}
		return o.s3.validate() // still the store of the backups
	}
	if o.series != 0 && (o.series < minSeries || o.series > maxSeries) {
		return fmt.Errorf("--monitoring-series %d: give between %d and %d", o.series, minSeries, maxSeries)
	}
	if o.address != "" {
		if _, _, err := gatewayAddress(o.address); err != nil {
			return err
		}
	}
	return o.s3.validate()
}

func (s siteS3) validate() error {
	if s.endpoint == "" {
		if s.bucket != "" || s.credentialsFile != "" || s.region != "" || s.caFile != "" || s.insecure {
			return errors.New("the --monitoring-s3-* options need --monitoring-s3-endpoint")
		}
		return nil
	}
	if strings.Contains(s.endpoint, "/") {
		return fmt.Errorf("--monitoring-s3-endpoint %q must be host[:port], without a scheme or path", s.endpoint)
	}
	if s.bucket == "" || s.credentialsFile == "" {
		return errors.New("--monitoring-s3-endpoint needs --monitoring-s3-bucket and --monitoring-s3-credentials-file")
	}
	if _, err := s.ca(); err != nil {
		return fmt.Errorf("--monitoring-s3-ca-file: %w", err)
	}
	_, _, err := readS3Credentials(s.credentialsFile)
	return err
}

// gatewayAddress splits host[:port], the port defaulting to the gateway's
// node port.
func gatewayAddress(a string) (string, int, error) {
	host, port := a, gatewayNodePort
	if h, p, err := net.SplitHostPort(a); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", 0, fmt.Errorf("--monitoring-address %q: %q is not a port", a, p)
		}
		host, port = h, n
	}
	if host == "" || strings.ContainsAny(host, "/ :") && net.ParseIP(host) == nil {
		return "", 0, fmt.Errorf("--monitoring-address %q is not host[:port]", a)
	}
	return host, port, nil
}

func readS3Credentials(path string) (string, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	access, secret, ok := strings.Cut(strings.TrimSpace(string(b)), ":")
	if !ok || access == "" || secret == "" {
		return "", "", fmt.Errorf("%s must hold one line access-key:secret-key", path)
	}
	return access, secret, nil
}

// imageRef splits an image reference into name and tag; a registry port is
// part of the name.
func imageRef(ref string) (name, tag string) {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i], ref[i+1:]
	}
	return ref, "latest"
}

// objectStoreOverlay is the bundled object store with its volume's size and a
// hash of the backups' key: it reads its keys only at start.
func (o monitoringOptions) objectStoreOverlay(keyHash string) []byte {
	b, _ := yaml.Marshal(map[string]any{
		keyResources: []any{"../config/monitoring/object-store"},
		"patches": []any{map[string]any{
			keyTarget: map[string]any{keyKind: "PersistentVolumeClaim", keyName: "seaweedfs-data"},
			keyPatch: fmt.Sprintf(`[{"op":"replace","path":"/spec/resources/requests/storage","value":%q}]`,
				o.storageSize),
		}, map[string]any{
			keyTarget: map[string]any{keyKind: "Deployment", keyName: "seaweedfs"},
			keyPatch: fmt.Sprintf(`[{"op":"add","path":"/spec/template/metadata/annotations",`+
				`"value":{"kurnik.run/object-store":%q}}]`, keyHash),
		}},
	})
	return b
}

// monitoringOverlay is the kustomization of Mimir and the gateway: the
// gateway's image, the certificate's address, and the hash of Mimir's
// object store settings.
func (o monitoringOptions) monitoringOverlay(image, s3Hash string) ([]byte, error) {
	repo, tag := imageRef(image)
	k := map[string]any{
		keyResources: []any{"../config/monitoring"},
		keyImages:    []any{map[string]any{keyName: "controller", "newName": repo, "newTag": tag}},
	}
	series := o.series
	if series == 0 {
		series = defaultSeries
	}
	r := sizeMimir(series)
	mimir, _ := json.Marshal([]any{
		map[string]any{patchOp: patchAdd, patchPath: "/spec/template/metadata/annotations",
			patchValue: map[string]any{"kurnik.run/object-store": s3Hash, annotationSeries: strconv.Itoa(series)}},
		map[string]any{patchOp: "replace", patchPath: "/spec/template/spec/containers/0/resources",
			patchValue: map[string]any{
				"requests": map[string]any{
					"cpu":     fmt.Sprintf("%dm", r.cpuMillicores),
					keyMemory: fmt.Sprintf("%dMi", r.memRequestMiB),
				},
				"limits": map[string]any{keyMemory: fmt.Sprintf("%dMi", r.memLimitMiB)},
			}},
	})
	patches := []any{map[string]any{
		keyTarget: map[string]any{keyKind: "Deployment", keyName: bundledBucket},
		keyPatch:  string(mimir),
	}}
	if o.address != "" {
		host, _, err := gatewayAddress(o.address)
		if err != nil {
			return nil, err
		}
		op := map[string]any{patchOp: patchAdd, patchPath: "/spec/dnsNames/-", patchValue: host}
		if net.ParseIP(host) != nil {
			op = map[string]any{patchOp: patchAdd, patchPath: "/spec/ipAddresses", patchValue: []any{host}}
		}
		b, _ := json.Marshal([]any{op})
		patches = append(patches, map[string]any{
			keyTarget: map[string]any{keyKind: "Certificate", keyName: gatewayName},
			keyPatch:  string(b),
		})
	}
	k["patches"] = patches
	return yaml.Marshal(k)
}

// runMonitoring is kurnik monitoring: managed monitoring alone, into an
// installation that has it not yet, or again with other options.
func runMonitoring(args []string) error {
	o := monitoringOptions{}
	var kubeContext, image string
	var load bool
	kindName := "kurnik"
	flags := flag.NewFlagSet("monitoring", flag.ContinueOnError)
	o.flags(flags)
	flags.StringVar(&kindName, "kind-cluster", kindName, "name of the local kind cluster")
	flags.StringVar(&kubeContext, "context", "", "kubectl context of the management cluster (default kind-<kind-cluster>)")
	flags.StringVar(&image, "operator-image", "ghcr.io/michalmedvecky/kurnik-operator:"+version,
		"image of the tenant operator, which also runs the monitoring gateway")
	flags.BoolVar(&load, "load-images", false, "load the operator image from the local Docker into kind (development)")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik monitoring [options]\n\n"+
			"Installs or updates managed monitoring in an installation, as kurnik init does.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if !o.enabled {
		return errors.New("--monitoring=false: nothing to do")
	}
	if err := o.validate(); err != nil {
		return err
	}
	if kubeContext == "" {
		kubeContext = "kind-" + kindName
	}
	if load {
		if err := run("kind", "load", "docker-image", flagName, kindName, image); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp("", "kurnik-monitoring-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.CopyFS(dir, kurnik.Manifests); err != nil {
		return err
	}
	return o.install(kubeContext, dir, image)
}

// previous is what an earlier run left: the gateway's URL and Mimir's
// object store settings.
type previous struct {
	url    string
	s3     map[string][]byte
	series int
}

func readPrevious(ctx string) (previous, error) {
	var p previous
	url, err := output("kubectl", flagContext, ctx, "-n", monitoringNS, "get", "configmap", gatewayName,
		"--ignore-not-found", "-o", "jsonpath={.data.url}")
	if err != nil {
		return p, fmt.Errorf("reading ConfigMap %s/%s: %w", monitoringNS, gatewayName, err)
	}
	p.url = strings.TrimSpace(url)
	series, err := output("kubectl", flagContext, ctx, "-n", monitoringNS, "get", "deployment", bundledBucket,
		"--ignore-not-found", "-o", `jsonpath={.spec.template.metadata.annotations.kurnik\.run/monitoring-series}`)
	if err != nil {
		return p, fmt.Errorf("reading Deployment %s/%s: %w", monitoringNS, bundledBucket, err)
	}
	p.series, _ = strconv.Atoi(strings.TrimSpace(series))
	data, err := output("kubectl", flagContext, ctx, "-n", monitoringNS, "get", "secret", "mimir-s3",
		"--ignore-not-found", "-o", "jsonpath={.data}")
	if err != nil {
		return p, fmt.Errorf("reading Secret %s/mimir-s3: %w", monitoringNS, err)
	}
	if strings.TrimSpace(data) != "" {
		if err := json.Unmarshal([]byte(data), &p.s3); err != nil {
			return p, err
		}
	}
	return p, nil
}

// endpoint is the object store an earlier run configured, if any.
func (p previous) endpoint() string { return string(p.s3[mimirEndpoint]) }

// fill takes what the options leave out from an earlier run, so running
// kurnik init again without the --monitoring-* options changes nothing.
func (o *monitoringOptions) fill(p previous) {
	if o.address == "" && p.url != "" {
		o.address = strings.TrimPrefix(p.url, "https://")
		fmt.Printf("  Keeping the gateway address %s\n", o.address)
	}
	if o.series == 0 && p.series >= minSeries && p.series <= maxSeries {
		o.series = p.series
		fmt.Printf("  Keeping Mimir sized for %d active series\n", o.series)
	}
	if o.s3.endpoint == "" && p.endpoint() != "" && p.endpoint() != bundledEndpoint {
		o.keepSiteS3 = true
		fmt.Printf("  Keeping the object store at %s\n", p.endpoint())
	}
}

// site says whether the installation uses its own object store.
func (o monitoringOptions) site() bool { return o.s3.endpoint != "" || o.keepSiteS3 }

// installMonitoring installs or updates managed monitoring in the cluster
// of kubectl context ctx, with the manifests unpacked in dir.
func (o monitoringOptions) install(ctx, dir, image string) error {
	prevEtcd, err := etcdStore(ctx)
	if err != nil {
		return err
	}
	if !o.enabled {
		if o.s3.endpoint == "" {
			if o.backupRecipients != "" {
				if prevEtcd == nil {
					return errors.New("--backup-recipients-file without a store for backups: without managed monitoring, " +
						"name your own S3 store with --monitoring-s3-endpoint and the options with it")
				}
				store := map[string]string{}
				for k, v := range prevEtcd {
					store[k] = string(v)
				}
				return o.applyEtcdStore(ctx, store, prevEtcd)
			}
			if prevEtcd == nil {
				fmt.Println("  Clusters' etcd is not backed up: without managed monitoring that needs your own S3 store,\n" +
					"  --monitoring-s3-endpoint and the options with it.")
			}
			return nil
		}
		step("Backups of clusters' etcd")
		env, err := o.siteStore()
		if err != nil {
			return err
		}
		return o.applyEtcdStore(ctx, siteEtcdStore(env), prevEtcd)
	}
	step("Managed monitoring")
	kubectl := func(args ...string) error { return run("kubectl", append([]string{flagContext, ctx}, args...)...) }
	if _, err := output("kubectl", flagContext, ctx, "get", "crd", "certificates.cert-manager.io"); err != nil {
		return errors.New("managed monitoring needs cert-manager, which clusterctl init installs; it is missing")
	}
	if err := kubectl("apply", "--server-side", "-f", filepath.Join(dir, "config/monitoring/namespace.yaml")); err != nil {
		return err
	}
	prev, err := readPrevious(ctx)
	if err != nil {
		return err
	}
	if prev.endpoint() == "" {
		prev.s3 = siteOfBackups(prevEtcd)
	}
	o.fill(prev)
	env, etcd, err := o.objectStoreSecrets(ctx, prev, prevEtcd)
	if err != nil {
		return err
	}
	applyKustomize := func(name string, k []byte) error {
		d := filepath.Join(dir, name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(d, "kustomization.yaml"), k, 0o600); err != nil {
			return err
		}
		return kubectl("apply", "--server-side", "-k", d)
	}
	if !o.site() {
		// The bucket before Mimir: Mimir does not create it.
		if err := applyKustomize("object-store-overlay", o.objectStoreOverlay(hashEnv(etcd))); err != nil {
			return err
		}
		if err := kubectl("-n", monitoringNS, "rollout", "status", "deploy/seaweedfs", "--timeout=5m"); err != nil {
			return err
		}
		if err := createBuckets(ctx, bucketWait); err != nil {
			return err
		}
	} else if prev.endpoint() == bundledEndpoint {
		// From the bundled store to the site's: the bundled one stops; its
		// volume, with the metrics so far, stays until deleted by hand.
		_ = kubectl("-n", monitoringNS, "delete", "deployment,service,networkpolicy", "seaweedfs", "--ignore-not-found")
		fmt.Printf("  The bundled object store is stopped. Its volume keeps the metrics stored so far; delete it\n"+
			"  when they are no longer needed: kubectl -n %s delete pvc seaweedfs-data\n", monitoringNS)
	}
	if err := o.applyEtcdStore(ctx, etcd, prevEtcd); err != nil {
		return err
	}
	if err := o.alerts.apply(ctx); err != nil {
		return err
	}
	// Mimir reads the limits file at start; the operator fills it.
	limits := "--from-literal=runtime.yaml=overrides: {}\n"
	if err := createIfMissing(ctx, "configmap", "kurnik-mimir-limits", limits); err != nil {
		return err
	}
	overlay, err := o.monitoringOverlay(image, hashEnv(env))
	if err != nil {
		return err
	}
	if err := applyKustomize("monitoring-overlay", overlay); err != nil {
		return err
	}
	for _, d := range []string{bundledBucket, gatewayName} { // the Deployments mimir and the gateway
		if err := kubectl("-n", monitoringNS, "rollout", "status", "deploy/"+d, "--timeout=5m"); err != nil {
			return err
		}
	}
	o.warnOvercommit(ctx)
	o.warnBackupRoom(ctx)
	if o.address == "" {
		fmt.Printf("  No --monitoring-address: clusters get no managed monitoring until it is set. Run kurnik init\n"+
			"  again with --monitoring-address <management cluster address>[:%d].\n", gatewayNodePort)
		return nil
	}
	host, port, _ := gatewayAddress(o.address)
	url := "https://" + net.JoinHostPort(host, strconv.Itoa(port))
	endpoint := object("ConfigMap", gatewayName, map[string]any{keyData: map[string]any{"url": url}})
	if err := apply(ctx, endpoint); err != nil {
		return err
	}
	fmt.Printf("  Tenant clusters send metrics to %s. Allow tenant networks to reach it.\n", url)
	return nil
}

// hashEnv is a short hash of Mimir's object store settings: in Mimir's pod
// template, a change restarts Mimir, which reads them only at start.
func hashEnv(env map[string]string) string {
	if env == nil {
		return ""
	}
	b, _ := json.Marshal(env) // map keys are sorted
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// objectStoreSecrets writes the S3 settings Mimir reads, and for the
// bundled store its access key. An existing key is kept: Mimir's data is
// under it. It returns the settings, and those of the backups of clusters'
// etcd, which use the same store.
func (o monitoringOptions) objectStoreSecrets(ctx string, prev previous, prevEtcd map[string][]byte) (
	env, etcd map[string]string, err error) {
	if o.keepSiteS3 {
		env = map[string]string{}
		for k, v := range prev.s3 {
			env[k] = string(v)
		}
		emptyIfUnset(env, mimirRegion, mimirCA, mimirCAPath)
		return env, siteEtcdStore(env), apply(ctx, secretManifest("mimir-s3", env))
	}
	if o.s3.endpoint != "" {
		if env, err = o.siteStore(); err != nil {
			return nil, nil, err
		}
		etcd = siteEtcdStore(env)
		_ = run("kubectl", flagContext, ctx, "-n", monitoringNS, "delete", "secret", "seaweedfs-s3", "--ignore-not-found")
	} else {
		env = map[string]string{}
		access, secret := bundledBucket, ""
		if prev.endpoint() == bundledEndpoint && len(prev.s3[mimirSecretKey]) > 0 {
			access, secret = string(prev.s3[mimirAccessKey]), string(prev.s3[mimirSecretKey])
		} else {
			b := make([]byte, 20)
			if _, err := rand.Read(b); err != nil {
				return nil, nil, err
			}
			secret = hex.EncodeToString(b)
		}
		env[mimirEndpoint], env[mimirBucket], env[mimirInsecure] = bundledEndpoint, bundledBucket, "true"
		env[mimirAccessKey], env[mimirSecretKey] = access, secret
		if etcd, err = bundledEtcdStore(prevEtcd); err != nil {
			return nil, nil, err
		}
		s3, err := seaweedS3Config(access, secret, etcd[controller.KeyStoreSecretKey])
		if err != nil {
			return nil, nil, err
		}
		if err := apply(ctx, secretManifest("seaweedfs-s3", map[string]string{"s3.json": string(s3)})); err != nil {
			return nil, nil, err
		}
	}
	emptyIfUnset(env, mimirRegion, mimirCA, mimirCAPath)
	return env, etcd, apply(ctx, secretManifest("mimir-s3", env))
}

// emptyIfUnset gives the settings that a store may lack an empty value. A
// Secret applied again without a key keeps the key: the API server moves
// stringData into data, which the apply does not own.
func emptyIfUnset(env map[string]string, keys ...string) {
	for _, k := range keys {
		if _, set := env[k]; !set {
			env[k] = ""
		}
	}
}

// siteStore checks the site's own store and returns Mimir's settings for it.
func (o monitoringOptions) siteStore() (map[string]string, error) {
	access, secret, err := readS3Credentials(o.s3.credentialsFile)
	if err != nil {
		return nil, err
	}
	fmt.Printf("  Checking bucket %s at %s\n", o.s3.bucket, o.s3.endpoint)
	if err := checkBucket(o.s3, access, secret); err != nil {
		return nil, err
	}
	env := map[string]string{
		mimirEndpoint:  o.s3.endpoint,
		mimirBucket:    o.s3.bucket,
		mimirRegion:    o.s3.region,
		mimirAccessKey: access,
		mimirSecretKey: secret,
		mimirInsecure:  strconv.FormatBool(o.s3.insecure),
	}
	ca, err := o.s3.ca()
	if len(ca) > 0 {
		env[mimirCA], env[mimirCAPath] = string(ca), mimirCAFile
	}
	return env, err
}

// bundledEndpoint is the bundled store's S3 service.
const bundledEndpoint = "seaweedfs." + monitoringNS + ".svc:8333"

// seaweedS3Config is SeaweedFS's identity file: a key for Mimir and one for
// the backups, each allowed only on its own bucket.
func seaweedS3Config(access, secret, etcdSecret string) ([]byte, error) {
	identity := func(b, access, secret string) map[string]any {
		return map[string]any{
			keyName:       b,
			"credentials": []any{map[string]any{"accessKey": access, "secretKey": secret}},
			"actions":     []any{"Admin:" + b, "Read:" + b, "Write:" + b, "List:" + b, "Tagging:" + b},
		}
	}
	return json.Marshal(map[string]any{"identities": []any{
		identity(bundledBucket, access, secret), identity(etcdBucket, etcdBucket, etcdSecret)}})
}

func secretManifest(name string, data map[string]string) []byte {
	return object(kindSecret, name, map[string]any{keyStringData: data})
}

// createIfMissing creates a ConfigMap or Secret in the monitoring
// namespace unless it exists, and never changes an existing one.
func createIfMissing(ctx, kind, name string, args ...string) error {
	cmd := exec.Command("kubectl",
		slices.Concat([]string{flagContext, ctx, "-n", monitoringNS, "create", kind, name}, args)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil && !strings.Contains(stderr.String(), "already exists") {
		return fmt.Errorf("creating %s %s: %w: %s", kind, name, err, stderr.String())
	}
	return nil
}

// bucketWait is how long an installation tries createBucket: SeaweedFS's S3
// port opens before its filer is ready.
const bucketWait = 3 * time.Minute

// createBuckets creates the bundled store's buckets, which neither Mimir nor
// the operator does.
func createBuckets(ctx string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for _, b := range []string{bundledBucket, etcdBucket} {
		if err := createBucket(ctx, b, deadline); err != nil {
			return err
		}
	}
	return nil
}

func createBucket(ctx, bucket string, deadline time.Time) error {
	for {
		_, _ = output("kubectl", flagContext, ctx, "-n", monitoringNS, "exec", "deploy/seaweedfs", "--",
			"sh", "-c", "echo 's3.bucket.create -name "+bucket+"' | weed shell")
		out, err := output("kubectl", flagContext, ctx, "-n", monitoringNS, "exec", "deploy/seaweedfs", "--",
			"sh", "-c", "echo s3.bucket.list | weed shell")
		if err == nil && hasBucket(out, bucket) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the bundled object store did not create bucket %s in time; see "+
				"kubectl -n %s logs deploy/seaweedfs", bucket, monitoringNS)
		}
		time.Sleep(5 * time.Second)
	}
}

// hasBucket reads the output of weed shell's s3.bucket.list.
func hasBucket(out, bucket string) bool {
	for l := range strings.SplitSeq(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 && strings.TrimSuffix(f[0], ":") == bucket {
			return true
		}
	}
	return false
}

// Sizing of Mimir (docs/monitoring-sizing.md), from the lab measurements of
// December 2026: working-set memory was 286 MiB idle and grew by up to
// 6.6 MiB per thousand active series (between 100,000 and 200,000); it
// peaks higher while the head is cut into a block every two hours.
// JSON patch keys.
const (
	patchOp    = "op"
	patchAdd   = "add"
	patchPath  = "path"
	patchValue = "value"
	keyMemory  = "memory"
)

const (
	annotationSeries = "kurnik.run/monitoring-series"
	defaultSeries    = 200000
	minSeries        = 10000
	maxSeries        = 2000000
)

type mimirSize struct{ memRequestMiB, memLimitMiB, cpuMillicores int }

// sizeMimir gives Mimir's requests and memory limit for a number of active
// series: the request is what the series take in steady state, the limit
// leaves room for the block cut and for queries.
func sizeMimir(series int) mimirSize {
	k := (series + 999) / 1000
	req := 300 + k*7
	return mimirSize{
		memRequestMiB: req,
		memLimitMiB:   (req*2 + 255) / 256 * 256,
		cpuMillicores: 100 + k/2,
	}
}

// warnOvercommit says when the tenants' series quotas add up to more than
// Mimir is sized for: tenants inside their own quotas could then together
// take Mimir past its memory, and its restart pauses every tenant's
// metrics.
func (o monitoringOptions) warnOvercommit(ctx string) {
	out, err := output("kubectl", flagContext, ctx, "get", "tenants",
		"-o", "jsonpath={range .items[*]}{.spec.quota.metrics.activeSeries}{\"\\n\"}{end}")
	if err != nil {
		return
	}
	series := o.series
	if series == 0 {
		series = defaultSeries
	}
	if sum := sumQuotas(out); sum > series {
		fmt.Printf("  Warning: the tenants' metrics quotas add up to %d active series, more than the %d Mimir is\n"+
			"  sized for. Run kurnik init again with --monitoring-series %d, or lower spec.quota.metrics.activeSeries\n"+
			"  of some tenants (docs/monitoring-sizing.md).\n", sum, series, sum)
	}
}

// warnBackupRoom says when the tenants' quotas for backups add up to more than
// the bundled store holds: backups could then take the room of the metrics.
func (o monitoringOptions) warnBackupRoom(ctx string) {
	size, err := resource.ParseQuantity(o.storageSize)
	if err != nil || o.site() {
		return
	}
	out, err := output("kubectl", flagContext, ctx, "get", "tenants",
		"-o", "jsonpath={range .items[*]}q{.spec.quota.etcdBackups.storageGiB}{\"\\n\"}{end}")
	if err != nil {
		return
	}
	if sum := sumBackupQuotas(out); sum<<30 > size.Value() {
		fmt.Printf("  Warning: the tenants' quotas for backups add up to %d GiB, more than the %s of the bundled object\n"+
			"  store, which the metrics share. Give your own S3 store (--monitoring-s3-endpoint), a larger\n"+
			"  --monitoring-storage-size, or lower spec.quota.etcdBackups.storageGiB of some tenants.\n", sum, o.storageSize)
	}
}

// sumBackupQuotas adds the tenants' quotas in GiB, one per line after a "q".
// A tenant without one has the default.
func sumBackupQuotas(lines string) (sum int64) {
	for l := range strings.SplitSeq(lines, "\n") {
		q, found := strings.CutPrefix(strings.TrimSpace(l), "q")
		if n, err := strconv.ParseInt(q, 10, 64); err == nil {
			sum += n
		} else if found {
			sum += controller.DefaultBackupGiB
		}
	}
	return sum
}

// sumQuotas adds the tenants' activeSeries, one per line.
func sumQuotas(lines string) int {
	sum := 0
	for l := range strings.SplitSeq(lines, "\n") {
		n, _ := strconv.Atoi(strings.TrimSpace(l))
		sum += n
	}
	return sum
}
