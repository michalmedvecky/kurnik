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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/client-go/tools/clientcmd"
)

// checkSignIn signs the caller in with a new kubeconfig. Who is refused sees
// only "Unauthorized", so it compares the token with what the cluster accepts.
func (k clusterKubeconfig) checkSignIn(kubeconfig []byte) error {
	cluster, _, err := k.read()
	if err != nil {
		return err
	}
	p, err := cluster.provider()
	if err != nil {
		return err
	}
	c, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return err
	}
	out, err := k.clusterKubectl("", c.AuthInfos[c.Contexts[c.CurrentContext].AuthInfo].Exec.Args...)
	if err != nil {
		return fmt.Errorf("signing in at %q: %w", p.IssuerURL, err)
	}
	lifetime, err := tokenLifetime(out)
	if err != nil {
		return err
	}
	limit := time.Duration(p.Limit) * time.Minute
	if limit > 0 && lifetime > limit {
		return fmt.Errorf("your provider %q issues tokens that live %s, and cluster %q accepts at most %s. "+
			"Set the ID token lifetime of client %q at the provider to %s or less",
			p.IssuerURL, lifetime, k.name, limit, p.ClientID, limit)
	}
	dir, err := os.MkdirTemp("", "kurnik-kubeconfig-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(file, kubeconfig, 0o600); err != nil {
		return err
	}
	who, err := k.clusterKubectl(file, "auth", "whoami", "-o",
		"jsonpath={.status.userInfo.username}, groups {.status.userInfo.groups}")
	if err != nil {
		return fmt.Errorf("you signed in at %q, but cluster %q does not take the token, which lives %s: %w",
			p.IssuerURL, k.name, lifetime, err)
	}
	accepted := "at most " + limit.String()
	if limit == 0 {
		accepted = "no limit it names (24h from standard-v0.7.0 and hosted-v0.3.0 on, none before)"
	}
	_, _ = fmt.Fprintf(k.log, "Signed in to cluster %s as %s. The token lives %s; the cluster accepts %s.\n",
		k.name, strings.TrimSpace(who), lifetime, accepted)
	return nil
}

// tokenLifetime reads how long the token in kubelogin's answer lives, from its
// issue to its end. The cluster checks the token; here it is only read.
func tokenLifetime(credential string) (time.Duration, error) {
	unreadable := errors.New("the plugin oidc-login gave no ID token that can be read")
	var c struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	if json.Unmarshal([]byte(credential), &c) != nil {
		return 0, unreadable
	}
	parts := strings.Split(c.Status.Token, ".")
	if len(parts) != 3 {
		return 0, unreadable
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0, unreadable
	}
	var claims struct {
		IssuedAt float64 `json:"iat"`
		Expires  float64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.IssuedAt == 0 || claims.Expires == 0 {
		return 0, unreadable
	}
	return time.Duration(claims.Expires-claims.IssuedAt) * time.Second, nil
}
