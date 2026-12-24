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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	api "k8s.io/client-go/tools/clientcmd/api"
)

// fakeCluster answers kubectl for one tenant cluster.
type fakeCluster struct {
	access map[string]string
	secret map[string]string // nil: may not be read
	mark   string
	oidc   map[string]any // the Cluster's variable; nil: as in access
	limit  int64          // the Cluster's limit on a token's life
	uid    types.UID      // the Cluster's, if not the one access is of
}

func (f fakeCluster) kubectl(args ...string) (string, error) {
	line := strings.Join(args, " ")
	answer := func(o any) (string, error) {
		b, err := json.Marshal(o)
		return string(b), err
	}
	switch {
	case strings.Contains(line, "get configmap web-access"):
		return answer(dataObject{Data: f.access,
			Metadata: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{UID: "1"}}}})
	case strings.Contains(line, "get secret web-ca"):
		if f.secret == nil {
			return "", errors.New("secrets is forbidden")
		}
		return answer(dataObject{Data: f.secret})
	case strings.Contains(line, "get clusters.cluster.x-k8s.io web"):
		oidc := f.oidc
		if oidc == nil {
			oidc = map[string]any{"issuerURL": f.access["oidcIssuerURL"], "clientID": f.access["oidcClientID"],
				"ca": f.access["oidcCA"], "maxTokenLifetimeMinutes": f.limit}
		}
		return answer(map[string]any{
			"metadata": map[string]any{"uid": cmp.Or(f.uid, "1"), "annotations": map[string]string{"kurnik.run/oidc": f.mark}},
			"spec": map[string]any{"topology": map[string]any{
				"variables": []any{map[string]any{"name": "nodeOS", "value": "ubuntu"},
					map[string]any{"name": "oidc", "value": oidc}}}}})
	case strings.HasPrefix(line, "auth whoami"):
		return "jana", nil
	}
	return "", errors.New("unexpected: " + line)
}

func (f fakeCluster) command() clusterKubeconfig {
	return clusterKubeconfig{name: "web", namespace: "tenant-team-a", lifetime: time.Hour,
		kubectl: f.kubectl, now: time.Now, log: io.Discard}
}

func signInCluster() fakeCluster {
	return fakeCluster{mark: "platform", access: map[string]string{"server": "https://192.0.2.20:6443", "ca.crt": "CERT",
		"oidcIssuerURL": "https://idp.example", "oidcClientID": "kubernetes", "oidcCA": "IDP", "oidcScopes": "email roles"}}
}

func TestKubeconfigSignIn(t *testing.T) {
	b, err := signInCluster().command().build()
	if err != nil {
		t.Fatal(err)
	}
	c, err := clientcmd.Load(b)
	if err != nil {
		t.Fatal(err)
	}
	cluster := c.Clusters[c.Contexts[c.CurrentContext].Cluster]
	user := c.AuthInfos[c.Contexts[c.CurrentContext].AuthInfo]
	if cluster.Server != "https://192.0.2.20:6443" || string(cluster.CertificateAuthorityData) != "CERT" {
		t.Errorf("cluster = %+v", cluster)
	}
	want := []string{"oidc-login", "get-token", "--oidc-issuer-url=https://idp.example", "--oidc-client-id=kubernetes",
		"--oidc-extra-scope=email", "--oidc-extra-scope=roles",
		"--certificate-authority-data=" + base64.StdEncoding.EncodeToString([]byte("IDP"))}
	if user.Exec == nil || user.Exec.Command != "kubectl" || !slices.Equal(user.Exec.Args, want) {
		t.Errorf("exec = %+v", user.Exec)
	}
	if user.Token != "" || len(user.ClientKeyData) > 0 {
		t.Error("the kubeconfig holds a secret")
	}
}

func TestKubeconfigProviderChoice(t *testing.T) {
	f := signInCluster()
	f.mark = ""
	delete(f.access, "oidcScopes")
	k := f.command()
	if _, err := k.build(); err == nil || !strings.Contains(err.Error(), "--own-provider") ||
		!strings.Contains(err.Error(), "https://idp.example") {
		t.Errorf("a provider the platform did not set: %v", err)
	}
	k.ownProvider, k.scopes = true, "openid,offline_access"
	if b, err := k.build(); err != nil || !strings.Contains(string(b), "--oidc-extra-scope=offline_access") {
		t.Errorf("with --own-provider: %v\n%s", err, b)
	}
	k.scopes = ""
	if b, err := k.build(); err != nil || !strings.Contains(string(b), "--oidc-extra-scope=groups") {
		t.Errorf("default scopes: %v\n%s", err, b)
	}
	delete(f.access, "oidcIssuerURL")
	if _, err := f.command().build(); err == nil || !strings.Contains(err.Error(), "--admin") {
		t.Errorf("a cluster without a provider: %v", err)
	}
}

// The file never says another provider than the Cluster, whose mark tells who
// chose it.
func TestKubeconfigOfAnotherCluster(t *testing.T) {
	f := signInCluster()
	f.oidc = map[string]any{"issuerURL": "https://other.example", "clientID": "kubernetes"}
	if _, err := f.command().build(); err == nil || !strings.Contains(err.Error(), "just changed") {
		t.Errorf("another provider in the ConfigMap: %v", err)
	}
	f = signInCluster()
	f.uid = "2"
	for _, admin := range []bool{false, true} {
		k := f.command()
		k.admin = admin
		if _, err := k.build(); err == nil || !strings.Contains(err.Error(), "earlier cluster") {
			t.Errorf("the ConfigMap of an earlier cluster, admin %v: %v", admin, err)
		}
	}
}

func clusterCA(t *testing.T) (crt, key string) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(100 * time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, private.Public(), private)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func TestKubeconfigAdmin(t *testing.T) {
	crt, key := clusterCA(t)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	f := fakeCluster{access: map[string]string{"server": "https://192.0.2.20:6443", "ca.crt": crt},
		secret: map[string]string{"tls.crt": b64(crt), "tls.key": b64(key)}}
	k := f.command()
	k.admin = true
	b, err := k.build()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), b64(key)) {
		t.Fatal("the CA's key is in the kubeconfig")
	}
	c, err := clientcmd.Load(b)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(c.AuthInfos["web-admin"].ClientCertificateData)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(crt))
	verify := func(at time.Time) error {
		_, err := cert.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: at,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		return err
	}
	if err := verify(time.Now()); err != nil {
		t.Error(err)
	}
	if verify(time.Now().Add(61*time.Minute)) == nil {
		t.Error("the certificate outlives its hour")
	}
	if cert.Subject.CommonName != "kurnik:admin:jana" ||
		!slices.Equal(cert.Subject.Organization, []string{"system:masters"}) {
		t.Errorf("subject = %v", cert.Subject)
	}

	f.secret = nil
	k = f.command()
	k.admin = true
	if _, err := k.build(); err == nil || !strings.Contains(err.Error(), "platform administrator") {
		t.Errorf("without the right to read the CA: %v", err)
	}
}

func TestKubeconfigOptions(t *testing.T) {
	for args, want := range map[string]string{
		"web":                                   "--tenant",
		"web --tenant a --lifetime 1h":          "--admin",
		"web --tenant a --admin --lifetime 25h": "24h",
		"web --tenant a --admin --lifetime 10s": "1m",
		"web --tenant a --admin --own-provider": "not for --admin",
		"web --tenant a --admin --check":        "not for --admin",
		"web --tenant a --scopes x":             "--own-provider",
		"web --tenant a more":                   "more",
		"--tenant a web --output x":             "comes first",
	} {
		if err := runKubeconfig(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
}

func TestWritePrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeClusterFile(path, "web", []byte("new")); err == nil {
		t.Error("a file of another kind is replaced")
	}
	config := func(contexts ...string) []byte {
		c := api.NewConfig()
		for _, name := range contexts {
			c.Contexts[name] = &api.Context{Cluster: name}
		}
		b, err := clientcmd.Write(*c)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if err := os.WriteFile(path, config("web", "kind-kurnik"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeClusterFile(path, "web", []byte("new")); err == nil {
		t.Error("a kubeconfig with another context is replaced")
	}
	if err := os.WriteFile(path, config("web"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeClusterFile(path, "web", []byte("new")); err != nil {
		t.Fatal(err)
	}
	i, err := os.Stat(path)
	b, _ := os.ReadFile(path)
	if err != nil || i.Mode().Perm() != 0o600 || string(b) != "new" {
		t.Errorf("%v %v %q", err, i.Mode(), b)
	}
}
