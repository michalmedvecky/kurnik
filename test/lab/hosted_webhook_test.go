//go:build lab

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

package lab

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	newWebhookNamespace = "new-webhooks"
	newWebhookRounds    = 20
	newWebhookYAML      = `apiVersion: apps/v1
kind: Deployment
metadata: {name: webhook}
spec:
  selector: {matchLabels: {app: webhook}}
  template:
    metadata: {labels: {app: webhook}}
    spec:
      containers:
      - name: webhook
        image: registry.k8s.io/e2e-test-images/agnhost:2.63.0
        args: [webhook, --port=8443, --tls-cert-file=/tls/tls.crt, --tls-private-key-file=/tls/tls.key]
        readinessProbe: {httpGet: {path: /readyz, port: 8443, scheme: HTTPS}, periodSeconds: 2}
        volumeMounts: [{name: tls, mountPath: /tls, readOnly: true}]
      volumes: [{name: tls, secret: {secretName: webhook}}]
`
)

// newWebhookCheck calls an admission webhook through a Service as soon as the
// Service has an endpoint, from both API servers, over and over with a new
// Service. The API servers reach it through the Konnectivity agents, and a
// node learns of a new Service up to half a second after another one. What is
// sent before that must not be lost (issue 291).
func (l *lab) newWebhookCheck(kubeconfig string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	servers := l.apiServers("app", kubeconfig)
	cert, key := webhookCertificate(t.Fatal)
	first := servers[0]
	if _, err := first.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: newWebhookNamespace}},
		metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := first.CoreV1().Secrets(newWebhookNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "webhook"},
		Type: corev1.SecretTypeTLS, Data: map[string][]byte{"tls.crt": cert, "tls.key": key}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if out, err := wl(newWebhookYAML, "-n", newWebhookNamespace, "apply", "-f", "-"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := wl("", "-n", newWebhookNamespace, "rollout", "status", "deploy/webhook", "--timeout=5m"); err != nil {
		t.Fatalf("the webhook's server: %v %s", err, out)
	}

	// The webhooks come first and each asks for a ConfigMap of its own. With
	// them known to both API servers, only the Service is new in a round.
	configs := first.AdmissionregistrationV1().ValidatingWebhookConfigurations()
	defer func() {
		for i := range newWebhookRounds {
			_ = configs.Delete(context.WithoutCancel(ctx), newWebhookName(i), metav1.DeleteOptions{})
		}
		_, _ = wl("", "delete", "namespace", newWebhookNamespace, "--wait=false")
	}()
	for i := range newWebhookRounds {
		if _, err := configs.Create(ctx, newWebhook(i, cert), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	// call has an API server ask webhook i, and returns its answer.
	call := func(c kubernetes.Interface, i int) string {
		_, err := c.CoreV1().ConfigMaps(newWebhookNamespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
			Name: newWebhookName(i), Labels: map[string]string{"round": strconv.Itoa(i)}}}, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		return errText(err)
	}
	const noService = `" not found`
	l.eventually("both API servers know the webhooks", 2*time.Minute, func() string {
		for n, c := range servers {
			for i := range newWebhookRounds {
				if answer := call(c, i); !strings.Contains(answer, noService) {
					return fmt.Sprintf("API server %d, webhook %d: %q", n, i, answer)
				}
			}
		}
		return ""
	})

	lost, refused, slowest := 0, 0, time.Duration(0)
	for i := range newWebhookRounds {
		if _, err := first.CoreV1().Services(newWebhookNamespace).Create(ctx, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: newWebhookName(i)},
			Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "webhook"},
				Ports: []corev1.ServicePort{{Port: 443, TargetPort: intstr.FromInt32(8443)}}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		for !hasEndpoint(ctx, first, newWebhookName(i)) {
			if ctx.Err() != nil {
				t.Fatalf("service %s got no endpoint", newWebhookName(i))
			}
			time.Sleep(20 * time.Millisecond)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		for n, c := range servers {
			wg.Go(func() {
				start := time.Now()
				answer, again := call(c, i), 0
				// An API server that does not know the Service yet has sent
				// nothing. A node that knows it without its pod refuses at once,
				// which is rare and not what this is about.
				for time.Since(start) < 10*time.Second &&
					(strings.Contains(answer, noService) || strings.Contains(answer, "connection refused")) {
					if strings.Contains(answer, "connection refused") {
						again++
					}
					time.Sleep(20 * time.Millisecond)
					answer = call(c, i)
				}
				mu.Lock()
				defer mu.Unlock()
				refused += again
				slowest = max(slowest, time.Since(start))
				if !strings.Contains(answer, "denied the request") {
					lost++
					t.Errorf("round %d: API server %d did not reach the webhook of a new Service: %q", i, n, answer)
				}
			})
		}
		wg.Wait()
	}
	measured(t, "webhooks of %d new Services, each called by %d API servers: %d calls lost, %d refused and repeated, the slowest took %s",
		newWebhookRounds, len(servers), lost, refused, slowest.Round(10*time.Millisecond))
}

// apiServers returns a client for each API server of a hosted cluster. The
// cluster's own address leads to any of them.
func (l *lab) apiServers(cluster, kubeconfig string) (clients []kubernetes.Interface) {
	t := l.t
	t.Helper()
	port, err := strconv.Atoi(l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.spec.clusterNetwork.apiServerPort}"))
	if err != nil {
		t.Fatal(err)
	}
	pods := strings.Fields(l.jsonpath("-n", l.ns, "get", "pods", "-l", "component.kamaji.clastix.io/datastore="+l.ns+"."+cluster,
		"-o", "jsonpath={.items[*].metadata.name}"))
	if len(pods) != 2 {
		t.Fatalf("API servers of cluster %s: %v, want 2", cluster, pods)
	}
	for _, pod := range pods {
		config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
		if err != nil {
			t.Fatal(err)
		}
		server, err := url.Parse(config.Host)
		if err != nil {
			t.Fatal(err)
		}
		address, stop := l.forward(l.ns, "pod/"+pod, port)
		t.Cleanup(stop)
		config.ServerName = server.Hostname()
		config.Host = "https://" + address
		config.Timeout = 30 * time.Second
		config.QPS = -1 // no limit: the calls must come at once
		client, err := kubernetes.NewForConfig(config)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, client)
	}
	return clients
}

func newWebhookName(i int) string { return fmt.Sprintf("new-%d", i) }

// newWebhook asks service new-<i> about the ConfigMaps of round i.
func newWebhook(i int, ca []byte) *admissionregistrationv1.ValidatingWebhookConfiguration {
	path, none, fail, timeout := "/always-deny", admissionregistrationv1.SideEffectClassNone, admissionregistrationv1.Fail, int32(5)
	return &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: newWebhookName(i)},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{{
			Name: newWebhookName(i) + ".example.com",
			ClientConfig: admissionregistrationv1.WebhookClientConfig{CABundle: ca,
				Service: &admissionregistrationv1.ServiceReference{Namespace: newWebhookNamespace, Name: newWebhookName(i), Path: &path}},
			Rules: []admissionregistrationv1.RuleWithOperations{{
				Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
				Rule:       admissionregistrationv1.Rule{APIGroups: []string{""}, APIVersions: []string{"v1"}, Resources: []string{"configmaps"}},
			}},
			NamespaceSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: newWebhookNamespace}},
			ObjectSelector:          &metav1.LabelSelector{MatchLabels: map[string]string{"round": strconv.Itoa(i)}},
			FailurePolicy:           &fail,
			SideEffects:             &none,
			TimeoutSeconds:          &timeout,
			AdmissionReviewVersions: []string{"v1"},
		}},
	}
}

func hasEndpoint(ctx context.Context, c kubernetes.Interface, service string) bool {
	slices, err := c.DiscoveryV1().EndpointSlices(newWebhookNamespace).List(ctx, metav1.ListOptions{LabelSelector: "kubernetes.io/service-name=" + service})
	if err != nil {
		return false
	}
	for _, s := range slices.Items {
		for _, e := range s.Endpoints {
			if e.Conditions.Ready != nil && *e.Conditions.Ready {
				return true
			}
		}
	}
	return false
}

// webhookCertificate is a certificate of its own authority for every Service
// of the namespace.
func webhookCertificate(fatal func(...any)) (cert, key []byte) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"*." + newWebhookNamespace + ".svc"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		fatal(err)
	}
	var c, k bytes.Buffer
	_ = pem.Encode(&c, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	_ = pem.Encode(&k, &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	return c.Bytes(), k.Bytes()
}
