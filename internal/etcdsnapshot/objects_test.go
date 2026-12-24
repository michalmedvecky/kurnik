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

package etcdsnapshot

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestObjects(t *testing.T) {
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			var o metav1.DeleteOptions
			if err := json.NewDecoder(r.Body).Decode(&o); err != nil || o.Preconditions == nil || *o.Preconditions.UID != "u1" {
				t.Errorf("deletion without the node's UID: %+v %v", o, err)
			}
			deleted = append(deleted, r.URL.Path)
			if strings.HasSuffix(r.URL.Path, "/gone") {
				w.WriteHeader(http.StatusNotFound)
			}
			if strings.HasSuffix(r.URL.Path, "/kept") {
				w.WriteHeader(http.StatusForbidden)
			}
		case r.URL.Path == "/api/v1/nodes" && strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList"):
			_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"web-1","uid":"u1","annotations":{"other":"x",
				"cluster.x-k8s.io/cluster-name":"web","cluster.x-k8s.io/cluster-namespace":"tenant-a","cluster.x-k8s.io/machine":"web-m"}}},
				{"metadata":{"name":"own"}}]}`)
		case r.URL.Query().Get("limit") != "" && r.URL.Query().Get("continue") == "":
			_, _ = io.WriteString(w, `{"metadata":{"continue":"next"},"items":[
				{"spec":{"persistentVolumeReclaimPolicy":"Retain","csi":{"driver":"d","volumeHandle":"r/n/s/vm-1-first"}}}]}`)
		case r.URL.Path == "/api/v1/persistentvolumes":
			_, _ = io.WriteString(w, `{"items":[{"spec":{"persistentVolumeReclaimPolicy":"Delete","csi":{"driver":"d","volumeHandle":"r/n/s/vm-1-pvc"}}},
				{"spec":{"persistentVolumeReclaimPolicy":"Retain","csi":{"driver":"d","volumeHandle":"r/n/s/vm-1-kept"}}},
				{"spec":{"csi":{"driver":"else","volumeHandle":"x"}}},{"spec":{"nfs":{"path":"/"}}}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	ctx, config := t.Context(), &rest.Config{Host: srv.URL}
	nodes, err := Nodes(ctx, config)
	if err != nil || len(nodes) != 2 || nodes[0].Name != "web-1" || nodes[0].UID != "u1" || nodes[0].Annotations.Cluster != "web" ||
		nodes[0].Annotations.Namespace != "tenant-a" || nodes[0].Annotations.Machine != "web-m" {
		t.Errorf("nodes %+v, %v", nodes, err)
	}
	if v, err := Volumes(ctx, config, "d"); err != nil || !slices.Equal(v, []string{"r/n/s/vm-1-pvc", "r/n/s/vm-1-kept"}) {
		t.Errorf("volumes %v, %v", v, err)
	}
	if v, err := RetainedDisks(ctx, config, "d", named("vm-1-"), 9); err != nil || !slices.Equal(v, []string{"vm-1-first", "vm-1-kept"}) {
		t.Errorf("retained disks %v, %v", v, err)
	}
	if v, err := RetainedDisks(ctx, config, "d", named("vm-1-"), 1); err != nil || !slices.Equal(v, []string{"vm-1-first"}) {
		t.Errorf("at most one retained disk: %v, %v", v, err)
	}
	if v, err := RetainedDisks(ctx, config, "d", named("vm-2-"), 9); err != nil || len(v) != 0 {
		t.Errorf("another cluster's retained disks: %v, %v", v, err)
	}
	for name, ok := range map[string]bool{"web-1": true, "gone": true, "kept": false, "../../namespaces/kube-system": false} {
		if err := DeleteNode(ctx, config, Node{Name: name, UID: "u1"}); (err == nil) != ok {
			t.Errorf("deleting node %s: %v", name, err)
		}
	}
	if len(deleted) != 3 {
		t.Errorf("deletions %v", deleted)
	}
}

// named wants the disks whose name starts with prefix.
func named(prefix string) func(string) bool {
	return func(handle string) bool { return strings.HasPrefix(handle[strings.LastIndex(handle, "/")+1:], prefix) }
}

func TestCreateVolume(t *testing.T) {
	status := http.StatusCreated
	var got corev1.PersistentVolume
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/persistentvolumes" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	v := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "db"}}
	config := &rest.Config{Host: srv.URL}
	if err := CreateVolume(t.Context(), config, v); err != nil || got.Name != "db" || got.Kind != "PersistentVolume" {
		t.Errorf("%v, sent %+v", err, got)
	}
	status = http.StatusConflict
	if err := CreateVolume(t.Context(), config, v); !errors.Is(err, ErrNameTaken) {
		t.Error(err)
	}
	status = http.StatusUnprocessableEntity
	if err := CreateVolume(t.Context(), config, v); err == nil || errors.Is(err, ErrNameTaken) {
		t.Error(err)
	}
}

// Nor can it keep the operator busy with a number that takes minutes to parse.
func TestHostileCapacity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"items":[{"spec":{"capacity":{"storage":"1234567890123456789012e100000000"},`+
			`"csi":{"driver":"d","volumeHandle":"r//s/vm-1-a"}}}]}`)
	}))
	defer srv.Close()
	start, n := time.Now(), 0
	err := EachVolume(t.Context(), &rest.Config{Host: srv.URL}, "d", func(*PersistentVolume) bool { n++; return true })
	if took := time.Since(start); err != nil || n != 1 || took > 5*time.Second {
		t.Errorf("%d volumes after %s, %v", n, took, err)
	}
}

// A tenant's API server cannot fill the operator's memory with a list.
func TestHostileLists(t *testing.T) {
	var item string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"items":[`)
		chunk := strings.Repeat(item, 1000)
		for range 100000 {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	config := &rest.Config{Host: srv.URL}
	for _, item = range []string{`{},`, `{"metadata":{"annotations":{"a":""}},"spec":{}},`} {
		for what, f := range map[string]func() error{
			"nodes":   func() error { _, err := Nodes(t.Context(), config); return err },
			"volumes": func() error { _, err := Volumes(t.Context(), config, "d"); return err },
			"disks":   func() error { _, err := RetainedDisks(t.Context(), config, "d", named("vm-1-"), 9); return err },
		} {
			var err error
			if heap := peakHeap(func() { err = f() }); err == nil || heap > 96 {
				t.Errorf("%s of %q: %d MiB, %v", what, item, heap, err)
			}
		}
	}
	// A list that has no end.
	endless := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"metadata":{"continue":"more"},"items":[]}`)
	}))
	defer endless.Close()
	if _, err := RetainedDisks(t.Context(), &rest.Config{Host: endless.URL}, "d", named("vm-1-"), 9); err == nil {
		t.Error("a list without an end was read to its end")
	}
	// Names as large as a page, one on each. What is kept is what counts:
	// without a limit it would be 100 MiB.
	long := strings.Repeat("a", 900<<10)
	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"metadata":{"continue":"more"},"items":[{"spec":{"persistentVolumeReclaimPolicy":"Retain",`+
			`"csi":{"driver":"d","volumeHandle":"`+long+`/vm-1-`+long[:100<<10]+`"}}}]}`)
	}))
	defer large.Close()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	disks, err := RetainedDisks(t.Context(), &rest.Config{Host: large.URL}, "d", named("vm-1-"), 60)
	runtime.GC()
	runtime.ReadMemStats(&after)
	if err != nil || len(disks) != 60 || len(disks[0]) != maxDiskName {
		t.Errorf("%d disks, %v", len(disks), err)
	}
	if kept := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) >> 20; kept > 10 {
		t.Errorf("%d MiB are kept of large names", kept)
	}
	runtime.KeepAlive(disks)
	// Many items that fit in the size.
	var l items[Node]
	if err := json.Unmarshal([]byte("["+strings.Repeat("{},", maxItems)+"{}]"), &l); err == nil || len(l) > maxItems+1 {
		t.Errorf("%d items, %v", len(l), err)
	}
}
