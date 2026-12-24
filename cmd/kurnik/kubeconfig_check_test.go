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
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestKubeconfigCheck(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limit, lives  int64 // minutes, seconds
		refused       bool
		wantErr, want string
	}{
		{"fits", 60, 3600, false, "",
			"as oidc:jana, groups [\"oidc:a\"]. The token lives 1h0m0s; the cluster accepts at most 1h0m0s."},
		{"lives too long", 60, 86400, false,
			"accepts at most 1h0m0s. Set the ID token lifetime of client \"kubernetes\"", ""},
		{"no limit named", 0, 86400, false, "", "no limit it names"},
		{"refused for another reason", 60, 600, true, "does not take the token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := signInCluster()
			f.limit = tc.limit
			k := f.command()
			var log strings.Builder
			k.log = &log
			token := "e30." + base64.RawURLEncoding.EncodeToString(
				fmt.Appendf(nil, `{"iat":1700000000,"exp":%d}`, 1700000000+tc.lives)) + ".c2ln"
			k.clusterKubectl = func(file string, args ...string) (string, error) {
				if args[0] == "oidc-login" {
					return `{"kind":"ExecCredential","status":{"token":"` + token + `"}}`, nil
				}
				if _, err := os.Stat(file); err != nil {
					t.Error(err)
				}
				if tc.refused {
					return "", errors.New("Unauthorized")
				}
				return `oidc:jana, groups ["oidc:a"]`, nil
			}
			b, err := k.build()
			if err != nil {
				t.Fatal(err)
			}
			err = k.checkSignIn(b)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("error %v, want %q", err, tc.wantErr)
			}
			if !strings.Contains(log.String(), tc.want) || strings.Contains(log.String()+fmt.Sprint(err), token) {
				t.Errorf("said %q", log.String())
			}
		})
	}
	for _, bad := range []string{"", "{}", `{"status":{"token":"a.b.c"}}`, `{"status":{"token":"a.e30.c"}}`} {
		if _, err := tokenLifetime(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}
