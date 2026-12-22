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
	"maps"
	"slices"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"9.2.4", "9.2.3", 1}, {"9.2.3", "9.2.3", 0}, {"9.2.2", "9.2.3", -1},
		{"9.3.1", "9.2.34", 1}, {"9.2.9", "9.2.34", -1}, {"9.2", "9.2.0", 0},
		{"9.2.3-1", "9.2.3", 0}, {"9.2.3~rc1", "9.2.4", -1}, {"10.0", "9.9.99", 1},
	} {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestPackageVersionsAndTooOld(t *testing.T) {
	c := fakeProxmox(t, map[string]string{"/api2/json/nodes/pve1/apt/versions": `[
		{"Package":"pve-manager","CurrentState":"Installed","OldVersion":"9.3.1","Version":"9.3.1"},
		{"Package":"libpve-access-control","CurrentState":"Installed","OldVersion":"9.2.2","Version":"9.2.4"},
		{"Package":"proxmox-ve","CurrentState":"NotInstalled","Version":"9.1.0"}]`})
	got, err := c.PackageVersions(context.Background(), "pve1")
	if err != nil {
		t.Fatal(err)
	}
	// The installed version counts, not the update the node could install,
	// and a package that is only available is not there.
	if want := map[string]string{"pve-manager": "9.3.1", "libpve-access-control": "9.2.2"}; !maps.Equal(got, want) {
		t.Fatalf("versions = %v, want %v", got, want)
	}
	old := TooOld(map[string]map[string]string{"pve1": got, "pve2": {"pve-manager": "9.3.1",
		"libpve-access-control": "9.2.4"}, "pve3": {"pve-manager": "9.2.9"}})
	want := []string{
		"pve1: libpve-access-control 9.2.2 (needs 9.2.3)",
		"pve3: libpve-access-control missing (needs 9.2.3)",
	}
	if !slices.Equal(old, want) {
		t.Errorf("TooOld = %q, want %q", old, want)
	}
}

func TestIsForbidden(t *testing.T) {
	for _, tc := range []struct {
		err  *APIError
		want bool
	}{
		{&APIError{Status: 403, Message: "Permission check failed"}, true},
		{&APIError{Status: 401}, true},
		{&APIError{Status: 500, Message: "Permission check failed (/vms/7999, VM.Allocate|Permissions.Modify)"}, true},
		{&APIError{Status: 400, Message: "role: Cannot add role 'Administrator' - requires 'Permissions.Modify' or superset of privileges."}, true},
		{&APIError{Status: 403, Message: "Permission check failed"}, true},
		{&APIError{Status: 500, Message: "pool 'x' does not exist"}, false},
		{&APIError{Status: 404}, false},
	} {
		if got := IsForbidden(tc.err); got != tc.want {
			t.Errorf("IsForbidden(%d %q) = %v, want %v", tc.err.Status, tc.err.Message, got, tc.want)
		}
	}
}
