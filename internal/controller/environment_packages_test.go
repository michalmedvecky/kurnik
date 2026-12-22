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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

func TestCheckPackages(t *testing.T) {
	// pve2 has the update available, but not installed.
	versions := map[string]string{
		"pve1": `[{"Package":"pve-manager","OldVersion":"9.3.1","Version":"9.3.1"},{"Package":"libpve-access-control","OldVersion":"9.2.4","Version":"9.2.4"}]`,
		"pve2": `[{"Package":"pve-manager","OldVersion":"9.3.1","Version":"9.3.1"},{"Package":"libpve-access-control","OldVersion":"9.2.2","Version":"9.2.4"}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api2/json/nodes/"), "/apt/versions")
		body, ok := versions[node]
		if !ok {
			http.Error(w, `{"message":"no such node"}`, http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"data":` + body + `}`))
	}))
	defer srv.Close()
	px := &proxmox.Client{BaseURL: srv.URL, HTTP: srv.Client()}

	for _, tc := range []struct {
		nodes  []string
		ok     bool
		reason string
		in     string
	}{
		{[]string{"pve1"}, true, "Supported", ""},
		{[]string{"pve1", "pve2"}, false, "TooOld", "pve2: libpve-access-control 9.2.2 (needs 9.2.3)"},
		{[]string{"pve1", "pve9"}, false, "ReadFailed", "node(s) pve9"},
		{[]string{"pve2", "pve9"}, false, "TooOld", "could not be read"},
	} {
		env := &kurnikv1.ProxmoxEnvironment{}
		checkPackages(context.Background(), px, env, tc.nodes)
		c := meta.FindStatusCondition(env.Status.Conditions, ConditionPackagesSupported)
		if c == nil || (c.Status == "True") != tc.ok || c.Reason != tc.reason || !strings.Contains(c.Message, tc.in) {
			t.Errorf("nodes %v: condition %+v, want %v/%s containing %q", tc.nodes, c, tc.ok, tc.reason, tc.in)
		}
	}
}
