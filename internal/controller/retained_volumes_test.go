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
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestRetainedVolumes(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		pv := func(policy, handle string) string {
			return fmt.Sprintf(`{"spec":{"persistentVolumeReclaimPolicy":%q,"csi":{"driver":%q,"volumeHandle":%q}}}`, policy, csiDriver, handle)
		}
		// The second is another cluster's, the third's number only begins alike.
		_, _ = io.WriteString(w, `{"items":[`+pv("Retain", "r//san/vm-7390-pvc-a")+","+pv("Retain", "r//san/vm-99999-pvc-b")+","+
			pv("Retain", "r//san/vm-73901-pvc-c")+","+pv("Delete", "r//san/vm-7390-pvc-d")+`]}`)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.ParseInt(u.Port(), 10, 64)
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	kubeconfig := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: "web-kubeconfig"},
		Data: map[string][]byte{"value": []byte(`{"apiVersion":"v1","kind":"Config","current-context":"a",` +
			`"contexts":[{"name":"a","context":{"cluster":"c","user":"u"}}],"users":[{"name":"u","user":{}}],` +
			`"clusters":[{"name":"c","cluster":{"server":"https://example.com","certificate-authority-data":"` + ca + `"}}]}`)}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(kubeconfig).Build()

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
	want := []string{"vm-7390-pvc-a"}
	for name, c := range map[string]struct {
		cluster *unstructured.Unstructured
		status  int
		want    []string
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
			got, err := RetainedVolumes(t.Context(), cl, c.cluster)
			if (err != nil) != c.fails || !slices.Equal(got, c.want) {
				t.Errorf("got %v, %v; want %v", got, err, c.want)
			}
		})
	}
}
