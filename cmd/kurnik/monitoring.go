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

	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik"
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
)

// object is a namespaced object of the monitoring namespace in YAML.
func object(kind, name string, fields map[string]any) []byte {
	o := map[string]any{"apiVersion": "v1", keyKind: kind,
		"metadata": map[string]any{keyName: name, "namespace": monitoringNS}}
	maps.Copy(o, fields)
	b, _ := yaml.Marshal(o)
	return b
}

type monitoringOptions struct {
	enabled bool
	// address is host[:port] at which tenant networks reach the gateway.
	address     string
	storageSize string
	s3          siteS3
}

// siteS3 is the installation's own object store; empty endpoint means the
// bundled one.
type siteS3 struct {
	endpoint, bucket, region, credentialsFile string
	insecure                                  bool
}

func (o *monitoringOptions) flags(f *flag.FlagSet) {
	f.BoolVar(&o.enabled, "monitoring", true,
		"install managed monitoring (Mimir, its object store and the monitoring gateway)")
	f.StringVar(&o.address, "monitoring-address", "",
		fmt.Sprintf("host[:port] at which tenant networks reach the monitoring gateway, the management cluster's "+
			"address (port %d by default); without it clusters get no managed monitoring yet", gatewayNodePort))
	f.StringVar(&o.storageSize, "monitoring-storage-size", "20Gi", "size of the bundled object store's volume")
	f.StringVar(&o.s3.endpoint, "monitoring-s3-endpoint", "",
		"host[:port] of the installation's own S3 store, instead of the bundled one")
	f.StringVar(&o.s3.bucket, "monitoring-s3-bucket", "", "bucket in that store, for kurnik's metrics only")
	f.StringVar(&o.s3.region, "monitoring-s3-region", "", "region of that store, if it needs one")
	f.StringVar(&o.s3.credentialsFile, "monitoring-s3-credentials-file", "",
		"file with one line access-key:secret-key for that bucket")
	f.BoolVar(&o.s3.insecure, "monitoring-s3-insecure", false, "talk to that store over plain HTTP")
}

// validate checks the options before anything is installed.
func (o monitoringOptions) validate() error {
	if !o.enabled {
		return nil
	}
	if o.address != "" {
		if _, _, err := gatewayAddress(o.address); err != nil {
			return err
		}
	}
	s := o.s3
	if s.endpoint == "" {
		if s.bucket != "" || s.credentialsFile != "" || s.region != "" || s.insecure {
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

// monitoringKind is the kind configuration that publishes the gateway's
// node port on the host, so tenant networks reach it at the host's address.
func monitoringKind() []byte {
	return fmt.Appendf(nil, "kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n- role: control-plane\n"+
		"  extraPortMappings:\n  - containerPort: %d\n    hostPort: %d\n    listenAddress: 0.0.0.0\n    protocol: TCP\n",
		gatewayNodePort, gatewayNodePort)
}

// monitoringOverlay is the kustomization kurnik init applies: the
// manifests, the gateway's image, the certificate's address and the object
// store's size. dir holds the unpacked manifests.
func (o monitoringOptions) monitoringOverlay(image string) ([]byte, error) {
	repo, tag, _ := strings.Cut(image, ":")
	k := map[string]any{
		"resources": []any{"../config/monitoring"},
		"images":    []any{map[string]any{keyName: "controller", "newName": repo, "newTag": tag}},
	}
	var patches []any
	if o.s3.endpoint == "" {
		k["resources"] = []any{"../config/monitoring", "../config/monitoring/object-store"}
		patches = append(patches, map[string]any{
			"target": map[string]any{keyKind: "PersistentVolumeClaim", keyName: "seaweedfs-data"},
			"patch": fmt.Sprintf(`[{"op":"replace","path":"/spec/resources/requests/storage","value":%q}]`,
				o.storageSize),
		})
	}
	if o.address != "" {
		host, _, err := gatewayAddress(o.address)
		if err != nil {
			return nil, err
		}
		field := "dnsNames"
		if net.ParseIP(host) != nil {
			field = "ipAddresses"
		}
		op := map[string]any{"op": "add", "path": "/spec/" + field, "value": []any{host}}
		if field == "dnsNames" {
			op = map[string]any{"op": "add", "path": "/spec/dnsNames/-", "value": host}
		}
		b, _ := json.Marshal([]any{op})
		patches = append(patches, map[string]any{
			"target": map[string]any{keyKind: "Certificate", keyName: gatewayName},
			"patch":  string(b),
		})
	}
	if len(patches) > 0 {
		k["patches"] = patches
	}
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
		if err := run("kind", "load", "docker-image", "--name", kindName, image); err != nil {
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

// installMonitoring installs or updates managed monitoring in the cluster
// of kubectl context ctx, with the manifests unpacked in dir.
func (o monitoringOptions) install(ctx, dir, image string) error {
	if !o.enabled {
		return nil
	}
	step("Managed monitoring")
	kubectl := func(args ...string) error { return run("kubectl", append([]string{flagContext, ctx}, args...)...) }
	if _, err := output("kubectl", flagContext, ctx, "get", "crd", "certificates.cert-manager.io"); err != nil {
		return errors.New("managed monitoring needs cert-manager, which clusterctl init installs; it is missing")
	}
	if err := kubectl("apply", "--server-side", "-f", filepath.Join(dir, "config/monitoring/namespace.yaml")); err != nil {
		return err
	}
	if err := o.objectStoreSecrets(ctx); err != nil {
		return err
	}
	// Mimir reads the limits file at start; the operator fills it.
	limits := "--from-literal=runtime.yaml=overrides: {}\n"
	if err := createIfMissing(ctx, "configmap", "kurnik-mimir-limits", limits); err != nil {
		return err
	}
	overlay, err := o.monitoringOverlay(image)
	if err != nil {
		return err
	}
	overlayDir := filepath.Join(dir, "monitoring-overlay")
	if err := os.MkdirAll(overlayDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(overlayDir, "kustomization.yaml"), overlay, 0o600); err != nil {
		return err
	}
	if err := kubectl("apply", "--server-side", "-k", overlayDir); err != nil {
		return err
	}
	if o.s3.endpoint == "" {
		if err := kubectl("-n", monitoringNS, "rollout", "status", "deploy/seaweedfs", "--timeout=5m"); err != nil {
			return err
		}
		if err := createBucket(ctx); err != nil {
			return err
		}
	}
	for _, d := range []string{bundledBucket, gatewayName} { // the Deployments mimir and the gateway
		if err := kubectl("-n", monitoringNS, "rollout", "status", "deploy/"+d, "--timeout=5m"); err != nil {
			return err
		}
	}
	if o.address == "" {
		fmt.Printf("  No --monitoring-address: clusters get no managed monitoring until it is set. Run kurnik init\n"+
			"  again with --monitoring-address <management cluster address>[:%d].\n", gatewayNodePort)
		return nil
	}
	host, port, _ := gatewayAddress(o.address)
	url := "https://" + net.JoinHostPort(host, strconv.Itoa(port))
	endpoint := object("ConfigMap", gatewayName, map[string]any{"data": map[string]any{"url": url}})
	if err := apply(ctx, endpoint); err != nil {
		return err
	}
	fmt.Printf("  Tenant clusters send metrics to %s. Allow tenant networks to reach it.\n", url)
	return nil
}

// objectStoreSecrets writes the S3 settings Mimir reads, and for the
// bundled store its access key. An existing key is kept: Mimir's data is
// under it.
func (o monitoringOptions) objectStoreSecrets(ctx string) error {
	env := map[string]string{"MIMIR_S3_INSECURE": "false"}
	if o.s3.endpoint != "" {
		access, secret, err := readS3Credentials(o.s3.credentialsFile)
		if err != nil {
			return err
		}
		fmt.Printf("  Checking bucket %s at %s\n", o.s3.bucket, o.s3.endpoint)
		if err := checkBucket(o.s3, access, secret); err != nil {
			return err
		}
		env["MIMIR_S3_ENDPOINT"], env["MIMIR_S3_BUCKET"] = o.s3.endpoint, o.s3.bucket
		env["MIMIR_S3_REGION"] = o.s3.region
		env["MIMIR_S3_ACCESS_KEY_ID"], env["MIMIR_S3_SECRET_ACCESS_KEY"] = access, secret
		env["MIMIR_S3_INSECURE"] = strconv.FormatBool(o.s3.insecure)
		_ = run("kubectl", flagContext, ctx, "-n", monitoringNS, "delete", "secret", "seaweedfs-s3", "--ignore-not-found")
	} else {
		access, secret := bundledBucket, ""
		old, err := output("kubectl", flagContext, ctx, "-n", monitoringNS, "get", "secret", "mimir-s3",
			"--ignore-not-found", "-o", "jsonpath={.data}")
		if err != nil {
			return fmt.Errorf("reading Secret %s/mimir-s3: %w", monitoringNS, err)
		}
		var data map[string][]byte
		if strings.TrimSpace(old) != "" {
			if err := json.Unmarshal([]byte(old), &data); err != nil {
				return err
			}
		}
		if string(data["MIMIR_S3_ENDPOINT"]) == bundledEndpoint && len(data["MIMIR_S3_SECRET_ACCESS_KEY"]) > 0 {
			access, secret = string(data["MIMIR_S3_ACCESS_KEY_ID"]), string(data["MIMIR_S3_SECRET_ACCESS_KEY"])
		} else {
			b := make([]byte, 20)
			if _, err := rand.Read(b); err != nil {
				return err
			}
			secret = hex.EncodeToString(b)
		}
		env["MIMIR_S3_ENDPOINT"], env["MIMIR_S3_BUCKET"], env["MIMIR_S3_INSECURE"] = bundledEndpoint, bundledBucket, "true"
		env["MIMIR_S3_ACCESS_KEY_ID"], env["MIMIR_S3_SECRET_ACCESS_KEY"] = access, secret
		s3, err := seaweedS3Config(access, secret)
		if err != nil {
			return err
		}
		if err := apply(ctx, secretManifest("seaweedfs-s3", map[string]string{"s3.json": string(s3)})); err != nil {
			return err
		}
	}
	return apply(ctx, secretManifest("mimir-s3", env))
}

// bundledEndpoint is the bundled store's S3 service.
const bundledEndpoint = "seaweedfs." + monitoringNS + ".svc:8333"

// seaweedS3Config is SeaweedFS's identity file: one key, allowed only on
// Mimir's bucket.
func seaweedS3Config(access, secret string) ([]byte, error) {
	b := bundledBucket
	return json.Marshal(map[string]any{"identities": []any{map[string]any{
		keyName:       bundledBucket,
		"credentials": []any{map[string]any{"accessKey": access, "secretKey": secret}},
		"actions":     []any{"Admin:" + b, "Read:" + b, "Write:" + b, "List:" + b, "Tagging:" + b},
	}}})
}

func secretManifest(name string, data map[string]string) []byte {
	return object("Secret", name, map[string]any{"stringData": data})
}

// createIfMissing creates a ConfigMap or Secret in the monitoring
// namespace unless it exists, and never changes an existing one.
func createIfMissing(ctx, kind, name string, args ...string) error {
	cmd := exec.Command("kubectl",
		slices.Concat([]string{flagContext, ctx, "-n", monitoringNS, "create", kind, name}, args)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil && !strings.Contains(stderr.String(), "AlreadyExists") {
		return fmt.Errorf("creating %s %s: %w: %s", kind, name, err, stderr.String())
	}
	return nil
}

// bucketWait is how long createBucket tries: SeaweedFS's S3 port opens
// before its filer is ready.
var bucketWait = 3 * time.Minute

// createBucket creates Mimir's bucket in the bundled store, which Mimir
// does not do itself.
func createBucket(ctx string) error {
	deadline := time.Now().Add(bucketWait)
	for {
		_, _ = output("kubectl", flagContext, ctx, "-n", monitoringNS, "exec", "deploy/seaweedfs", "--",
			"sh", "-c", "echo 's3.bucket.create -name "+bundledBucket+"' | weed shell")
		out, err := output("kubectl", flagContext, ctx, "-n", monitoringNS, "exec", "deploy/seaweedfs", "--",
			"sh", "-c", "echo s3.bucket.list | weed shell")
		if err == nil && hasBucket(out, bundledBucket) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the bundled object store did not create bucket %s within %s; see "+
				"kubectl -n %s logs deploy/seaweedfs", bundledBucket, bucketWait, monitoringNS)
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
