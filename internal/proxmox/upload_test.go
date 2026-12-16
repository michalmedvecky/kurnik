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

package proxmox

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpload(t *testing.T) {
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength <= 0 || len(r.TransferEncoding) > 0 {
			http.Error(w, "chunked transfer encoding not supported", http.StatusNotImplemented)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f, h, err := r.FormFile("filename")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(f)
		got = r.FormValue("content") + " " + h.Filename + " " + string(b)
		_, _ = io.WriteString(w, `{"data":"UPID:pve1:1:2:3:imgcopy::x:"}`)
	}))
	defer srv.Close()
	g := &Guard{Prefix: "kurnik-image-", TemplateVMID: 7001, SharedStorage: []string{"import"}}
	c, err := NewClient(srv.URL, "a@pve!t", "s", nil, true, g)
	if err != nil {
		t.Fatal(err)
	}
	upid, err := c.Upload(context.Background(), "pve1", "import", "import", "kurnik-image-x.qcow2",
		strings.NewReader("IMAGE"), 5)
	if err != nil || !strings.HasPrefix(upid, "UPID:") {
		t.Fatalf("upload: %q %v", upid, err)
	}
	if got != "import kurnik-image-x.qcow2 IMAGE" {
		t.Fatalf("server saw %q", got)
	}
	if _, err := c.Upload(context.Background(), "pve1", "local", "import", "kurnik-image-x.qcow2",
		strings.NewReader("IMAGE"), 5); err == nil {
		t.Fatal("upload to a storage the guard does not allow went through")
	}
}
