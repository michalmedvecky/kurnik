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
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	api "k8s.io/client-go/tools/clientcmd/api"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const kubeconfigUsage = `Usage: kurnik kubeconfig NAME --tenant TENANT [options]

Writes a kubeconfig for a tenant cluster to standard output, or to --output,
which may hold an older kubeconfig of a cluster of that name.

By default people sign in with it at the cluster's identity provider, through
the kubectl plugin oidc-login (kubelogin). The file holds no secret; what it
gives ends with the provider's token.

A cluster whose owner chose an identity provider of their own is refused,
because the sign-in would go there; --own-provider accepts it.

With --check it then signs you in with that file and says who you are in the
cluster, how long your token lives and how long a token may live there.

With --admin it is the platform administrator's way in when the provider is
down or there is none: a client certificate that ends after --lifetime. It
needs the right to read Secrets in the tenant's namespace.
`

const (
	adminLifetime    = time.Hour
	adminLifetimeMax = 24 * time.Hour
	adminLifetimeMin = time.Minute
	// clockSkew is how far a node's clock may be behind this machine's.
	clockSkew = 5 * time.Minute
)

// clusterKubeconfig is one run of kurnik kubeconfig.
type clusterKubeconfig struct {
	name, namespace string
	admin           bool
	ownProvider     bool
	check           bool
	scopes          string
	lifetime        time.Duration

	// kubectl returns what kubectl prints on standard output.
	kubectl func(args ...string) (string, error)
	// clusterKubectl does the same with the kubeconfig in a file, if any, and may ask
	// the person at the terminal.
	clusterKubectl func(file string, args ...string) (string, error)
	now            func() time.Time
	log            io.Writer
}

func runKubeconfig(args []string) error {
	k := clusterKubeconfig{now: time.Now, log: os.Stderr}
	var tenant, context, kubeconfig, output string
	flags := flag.NewFlagSet("kubeconfig", flag.ContinueOnError)
	flags.StringVar(&tenant, "tenant", "", "the cluster's tenant (required)")
	flags.StringVar(&output, "output", "-", "file to write, readable by you only; - is standard output")
	flags.BoolVar(&k.admin, "admin", false, "a short-lived administrator's certificate instead of sign-in")
	flags.DurationVar(&k.lifetime, "lifetime", adminLifetime, "how long an --admin certificate is valid, at most 24h")
	flags.BoolVar(&k.ownProvider, "own-provider", false, "accept an identity provider the cluster's owner chose")
	flags.BoolVar(&k.check, "check", false, "sign in with the new file and say what the cluster makes of it")
	flags.StringVar(&k.scopes, "scopes", "",
		"scopes to ask an --own-provider for next to openid, separated by commas (default \"email,groups\")")
	flags.StringVar(&context, "context", "",
		"context of the management cluster in your kubeconfig (default: the current one)")
	flags.StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig to use (default: as kubectl)")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), kubeconfigUsage+"\n")
		flags.PrintDefaults()
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		k.name, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if k.name == "" && flags.NArg() == 1 {
		k.name = flags.Arg(0)
	} else if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; the cluster's name comes first, then the options", flags.Arg(0))
	}
	if k.name == "" || tenant == "" {
		return errors.New("the cluster's name and --tenant are needed; kurnik kubeconfig -h says more")
	}
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "lifetime" })
	if err := k.validate(given); err != nil {
		return err
	}
	k.namespace = controller.TenantNamespace(tenant)
	if err := needTools("kubectl"); err != nil {
		return err
	}
	var global []string
	if context != "" {
		global = append(global, flagContext, context)
	}
	if kubeconfig != "" {
		global = append(global, "--kubeconfig", kubeconfig)
	}
	k.kubectl = func(args ...string) (string, error) {
		out, err := exec.Command("kubectl", append(slices.Clip(global), args...)...).Output()
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			err = errors.New(strings.TrimSpace(string(exit.Stderr)))
		}
		return string(out), err
	}
	k.clusterKubectl = func(file string, args ...string) (string, error) {
		if file != "" {
			args = append([]string{"--kubeconfig", file}, args...)
		}
		cmd := exec.Command("kubectl", args...)
		var stderr strings.Builder
		cmd.Stdin, cmd.Stderr = os.Stdin, io.MultiWriter(&stderr, os.Stderr)
		out, err := cmd.Output()
		if err != nil {
			err = errors.New(cmp.Or(strings.TrimSpace(stderr.String()), err.Error()))
		}
		return string(out), err
	}
	b, err := k.build()
	if err != nil {
		return err
	}
	if output == "-" {
		_, err = os.Stdout.Write(b)
	} else {
		err = writeClusterFile(output, k.name, b)
	}
	if err != nil || !k.check {
		return err
	}
	return k.checkSignIn(b)
}

// validate refuses options that do not go together; lifetimeGiven tells
// whether --lifetime was among them.
func (k clusterKubeconfig) validate(lifetimeGiven bool) error {
	if lifetimeGiven && !k.admin {
		return errors.New("--lifetime goes with --admin; how long a sign-in lasts is the identity provider's setting")
	}
	if k.lifetime < adminLifetimeMin || k.lifetime > adminLifetimeMax {
		return fmt.Errorf("--lifetime %s: it must be between %s and %s", k.lifetime, adminLifetimeMin, adminLifetimeMax)
	}
	if k.admin && (k.ownProvider || k.check || k.scopes != "") {
		return errors.New("--own-provider, --check and --scopes are for a sign-in, not for --admin")
	}
	if k.scopes != "" && !k.ownProvider {
		return errors.New("--scopes goes with --own-provider; for the platform's provider, " +
			"kurnik init --oidc-scopes sets them")
	}
	return nil
}

// writeClusterFile writes the file of one cluster. It replaces an older file of
// the same cluster, but not a kubeconfig with other contexts, or another file.
func writeClusterFile(path, name string, b []byte) error {
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(old) > 0 {
		c, err := clientcmd.Load(old)
		if err != nil || len(c.Contexts) != 1 || c.Contexts[name] == nil {
			return fmt.Errorf("%s holds something else than a kubeconfig of cluster %q only; give another --output", path, name)
		}
	}
	return writePrivate(path, b)
}

// writePrivate replaces a file with one only its owner can read, also when
// the old one was open to others.
func writePrivate(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // mode 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err := errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// dataObject is a ConfigMap or a Secret.
type dataObject struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Data     map[string]string `json:"data"`
}

// clusterObject is what matters here of a Cluster.
type clusterObject struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Topology struct {
			Variables    []classVariable `json:"variables"`
			ControlPlane struct {
				Variables struct {
					Overrides []classVariable `json:"overrides"`
				} `json:"variables"`
			} `json:"controlPlane"`
		} `json:"topology"`
	} `json:"spec"`
}

type classVariable struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

// provider is the class variable oidc.
type provider struct {
	IssuerURL string `json:"issuerURL"`
	ClientID  string `json:"clientID"`
	CA        string `json:"ca"`
	// Limit is the longest life of a token in minutes, 0 when not set.
	Limit int64 `json:"maxTokenLifetimeMinutes"`
}

// provider returns the identity provider set in the Cluster, empty for none.
func (c clusterObject) provider() (p provider, err error) {
	for _, v := range c.Spec.Topology.ControlPlane.Variables.Overrides {
		if v.Name == "oidc" {
			return p, errors.New("the control plane has another one of its own, an override, " +
				"so it is unclear where people sign in")
		}
	}
	for _, v := range c.Spec.Topology.Variables {
		if v.Name == "oidc" {
			err = json.Unmarshal(v.Value, &p)
		}
	}
	return p, err
}

func (k clusterKubeconfig) get(kind, name string, into any) error {
	out, err := k.kubectl("-n", k.namespace, "get", kind, name, "-o", "json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), into); err != nil {
		return fmt.Errorf("kubectl's answer cannot be read: %w", err)
	}
	return nil
}

// read returns the Cluster and its access ConfigMap, which must be of the
// same Cluster: one may have been made again under its name.
func (k clusterKubeconfig) read() (c clusterObject, access map[string]string, err error) {
	if err := k.get("clusters.cluster.x-k8s.io", k.name, &c); err != nil {
		return c, nil, fmt.Errorf("reading cluster %q in %s: %w", k.name, k.namespace, err)
	}
	var cm dataObject
	if err := k.get("configmap", k.name+controller.AccessSuffix, &cm); err != nil {
		return c, nil, fmt.Errorf("reading how cluster %q in %s is reached; "+
			"it is written once the cluster has an address: %w", k.name, k.namespace, err)
	}
	if !slices.ContainsFunc(cm.Metadata.OwnerReferences, func(o metav1.OwnerReference) bool {
		return o.UID == c.Metadata.UID
	}) {
		return c, nil, fmt.Errorf("cluster %q in %s has no address yet: ConfigMap %s is of an earlier cluster of that name",
			k.name, k.namespace, cm.Metadata.Name)
	}
	return c, cm.Data, nil
}

func (k clusterKubeconfig) build() ([]byte, error) {
	cluster, access, err := k.read()
	if err != nil {
		return nil, err
	}
	user, who := api.NewAuthInfo(), k.name+"-oidc"
	if k.admin {
		who = k.name + "-admin"
		user.ClientCertificateData, user.ClientKeyData, err = k.adminCertificate(access[controller.KeyAccessCA])
	} else {
		user.Exec, err = k.signIn(cluster, access)
	}
	if err != nil {
		return nil, err
	}
	c := api.NewConfig()
	c.Clusters[k.name] = &api.Cluster{Server: access[controller.KeyAccessServer],
		CertificateAuthorityData: []byte(access[controller.KeyAccessCA])}
	c.AuthInfos[who] = user
	c.Contexts[k.name] = &api.Context{Cluster: k.name, AuthInfo: who}
	c.CurrentContext = k.name
	return clientcmd.Write(*c)
}

// signIn runs kubelogin, which opens the browser, keeps the provider's tokens
// and refreshes them.
func (k clusterKubeconfig) signIn(cluster clusterObject, access map[string]string) (*api.ExecConfig, error) {
	p, err := cluster.provider()
	if err != nil {
		return nil, fmt.Errorf("variable oidc of cluster %q cannot be read: %w", k.name, err)
	}
	if p.IssuerURL == "" || p.ClientID == "" {
		return nil, fmt.Errorf("cluster %q trusts no identity provider, so nobody can sign in to it. "+
			"Set its variable oidc, or use --admin as a platform administrator", k.name)
	}
	if p != (provider{access[controller.KeyAccessOIDCIssuerURL], access[controller.KeyAccessOIDCClientID],
		access[controller.KeyAccessOIDCCA], p.Limit}) {
		return nil, fmt.Errorf("the identity provider of cluster %q has just changed; try again in a minute", k.name)
	}
	if cluster.Metadata.Annotations[controller.AnnotationOIDC] != controller.OIDCFromPlatform && !k.ownProvider {
		return nil, fmt.Errorf("cluster %q signs people in at %q with client ID %q, which an owner of the tenant chose, "+
			"not the platform. If you trust it with your account, add --own-provider", k.name, p.IssuerURL, p.ClientID)
	}
	args := []string{"oidc-login", "get-token", "--oidc-issuer-url=" + p.IssuerURL, "--oidc-client-id=" + p.ClientID}
	scopes := cmp.Or(strings.ReplaceAll(k.scopes, ",", " "), access[controller.KeyAccessOIDCScopes],
		controller.DefaultOIDCScopes)
	for s := range strings.FieldsSeq(scopes) {
		args = append(args, "--oidc-extra-scope="+s)
	}
	if p.CA != "" {
		args = append(args, "--certificate-authority-data="+base64.StdEncoding.EncodeToString([]byte(p.CA)))
	}
	// kubectl shows an install hint only when it cannot find the command, and
	// here the command is kubectl.
	_, _ = fmt.Fprintln(k.log, "Signing in needs the kubectl plugin oidc-login: kubectl krew install oidc-login, "+
		"or https://github.com/int128/kubelogin")
	return &api.ExecConfig{APIVersion: "client.authentication.k8s.io/v1", Command: "kubectl", Args: args,
		InteractiveMode: api.IfAvailableExecInteractiveMode}, nil
}

// adminCertificate signs a client certificate with the cluster's own CA. Its
// name says who asked for it.
func (k clusterKubeconfig) adminCertificate(caPEM string) (cert, key []byte, err error) {
	var secret dataObject
	if err := k.get("secret", k.name+"-ca", &secret); err != nil {
		return nil, nil, fmt.Errorf("reading the CA of cluster %q, which only a platform administrator can: %w", k.name, err)
	}
	crt, err := base64.StdEncoding.DecodeString(secret.Data["tls.crt"])
	if err != nil {
		return nil, nil, err
	}
	caKey, err := base64.StdEncoding.DecodeString(secret.Data["tls.key"])
	if err != nil {
		return nil, nil, err
	}
	pair, err := tls.X509KeyPair(crt, caKey)
	if err != nil {
		return nil, nil, fmt.Errorf("the CA of cluster %q: %w", k.name, err)
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok || string(crt) != caPEM {
		return nil, nil, fmt.Errorf("the CA of cluster %q is not the one its API server is reached with", k.name)
	}
	who, err := k.kubectl("auth", "whoami", "-o", "jsonpath={.status.userInfo.username}")
	if err == nil && who == "" {
		err = errors.New("it gave no name")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("asking the management cluster who you are: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := k.now()
	until := now.Add(k.lifetime)
	template := &x509.Certificate{SerialNumber: serial,
		// system:masters as in Cluster API's own kubeconfig: it works also
		// when the cluster's role bindings are broken.
		Subject:   pkix.Name{CommonName: "kurnik:admin:" + who, Organization: []string{"system:masters"}},
		NotBefore: now.Add(-clockSkew), NotAfter: until,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, pair.Leaf, private.Public(), signer)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return nil, nil, err
	}
	_, _ = fmt.Fprintf(k.log, "Administrator of cluster %s as %s until %s. It cannot be withdrawn before that.\n",
		k.name, template.Subject.CommonName, until.Local().Format(time.RFC3339))
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}
