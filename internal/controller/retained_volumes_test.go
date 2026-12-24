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

package controller

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// workloadAPI serves a cluster's API, and returns its address and the
// kubeconfig Secret of the cluster web in tenant-a.
func workloadAPI(t *testing.T, h http.HandlerFunc) (*url.URL, *corev1.Secret) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	return u, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: "web-kubeconfig"},
		Data: map[string][]byte{"value": []byte(`{"apiVersion":"v1","kind":"Config","current-context":"a",` +
			`"contexts":[{"name":"a","context":{"cluster":"c","user":"u"}}],"users":[{"name":"u","user":{}}],` +
			`"clusters":[{"name":"c","cluster":{"server":"https://example.com","certificate-authority-data":"` + ca + `"}}]}`)}}
}

func TestRetainedVolumes(t *testing.T) {
	status := http.StatusOK
	u, kubeconfig := workloadAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		pv := func(policy, handle string) string {
			return fmt.Sprintf(`{"spec":{"persistentVolumeReclaimPolicy":%q,"csi":{"driver":%q,"volumeHandle":%q}}}`, policy, csiDriver, handle)
		}
		// The second is another cluster's, the third's number only begins alike.
		_, _ = io.WriteString(w, `{"items":[`+pv("Retain", "r//san/vm-7390-pvc-a")+","+pv("Retain", "r//san/vm-99999-pvc-b")+","+
			pv("Retain", "r//san/vm-73901-pvc-c")+","+pv("Delete", "r//san/vm-7390-pvc-d")+","+
			strings.ReplaceAll(pv("Retain", "r//san/vm-7390-pvc-eESC[2J"), "ESC", `\u001b`)+`]}`)
	})
	port, _ := strconv.ParseInt(u.Port(), 10, 64)
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(kubeconfig).Build()
	v := NewRetainedVolumes(cl)

	cluster := func(name string, up bool, annotations map[string]string) *unstructured.Unstructured {
		c := &unstructured.Unstructured{Object: map[string]any{
			"spec":   map[string]any{"controlPlaneEndpoint": map[string]any{"host": u.Hostname(), "port": port}},
			"status": map[string]any{"initialization": map[string]any{"controlPlaneInitialized": up}}}}
		c.SetNamespace("tenant-a")
		c.SetName(name)
		c.SetAnnotations(annotations)
		return c
	}
	granted := map[string]string{AnnotationControllerVMID: "7390"}
	restoring := map[string]string{AnnotationControllerVMID: "7390", AnnotationEtcdRestore: "{}"}
	const want = "vm-7390-pvc-a, vm-7390-pvc-e?[2J"
	for name, c := range map[string]struct {
		cluster *unstructured.Unstructured
		status  int
		want    string
		fails   bool
	}{
		"running":              {cluster: cluster("web", true, granted), want: want},
		"never granted":        {cluster: cluster("web", true, nil)},
		"API never came up":    {cluster: cluster("web", false, granted)},
		"control plane remade": {cluster: cluster("web", false, restoring), want: want},
		"no kubeconfig":        {cluster: cluster("lost", true, granted), fails: true},
		"API does not answer":  {cluster: cluster("web", true, granted), status: http.StatusServiceUnavailable, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			status = max(c.status, http.StatusOK)
			got, err := v.Of(t.Context(), c.cluster)
			if (err != nil) != c.fails || got != c.want {
				t.Errorf("got %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestRetainedVolumesTakesTurns(t *testing.T) {
	v := NewRetainedVolumes(nil)
	soon := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	first, err := v.turn(soon(), "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.turn(soon(), "tenant-a"); err == nil {
		t.Error("two clusters of one tenant are asked at once")
	}
	for i := range questions - 1 {
		if _, err := v.turn(soon(), "tenant-"+strconv.Itoa(i)); err != nil {
			t.Errorf("another tenant waits: %v", err)
		}
	}
	if _, err := v.turn(soon(), "tenant-z"); err == nil {
		t.Errorf("more than %d clusters are asked at once", questions)
	}
	v.waiting["tenant-y"] = maxWaiting
	if _, err := v.turn(t.Context(), "tenant-y"); err == nil {
		t.Error("any number of deletions waits")
	}
	first()
	if _, err := v.turn(soon(), "tenant-a"); err != nil {
		t.Errorf("no turn after the first has ended: %v", err)
	}
	if len(v.waiting) != 1 {
		t.Errorf("waiting %v", v.waiting)
	}
}

// Asking whether a node's network works never waits for a turn, or the
// clusters of one tenant would take every worker of the address controller.
func TestNetworkUpDoesNotWait(t *testing.T) {
	v := NewRetainedVolumes(nil)
	done := v.turnNow("tenant-a")
	c := &unstructured.Unstructured{}
	c.SetNamespace("tenant-a")
	start := time.Now()
	if err := v.NetworkUp(t.Context(), c, "web-1"); !errors.Is(err, errBusy) {
		t.Errorf("got %v, want busy", err)
	}
	if took := time.Since(start); took > networkAnswer/2 {
		t.Errorf("waited %s", took)
	}
	done()
	if v.turnNow("tenant-a") == nil {
		t.Error("the turn was not given back")
	}
}
