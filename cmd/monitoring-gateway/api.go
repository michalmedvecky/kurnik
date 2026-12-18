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
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// The API server's front-proxy settings, which every cluster publishes
// for extension API servers.
const (
	authNamespace = "kube-system"
	authConfigMap = "extension-apiserver-authentication"
	keyCA         = "requestheader-client-ca-file"
	keyNames      = "requestheader-allowed-names"
	keyUser       = "requestheader-username-headers"
	keyGroup      = "requestheader-group-headers"
	keyExtra      = "requestheader-extra-headers-prefix"
)

// frontProxySettings reads the front-proxy settings from the ConfigMap.
func frontProxySettings(ctx context.Context, cs kubernetes.Interface) (monitoring.FrontProxySettings, error) {
	s := monitoring.FrontProxySettings{}
	cm, err := cs.CoreV1().ConfigMaps(authNamespace).Get(ctx, authConfigMap, metav1.GetOptions{})
	if err != nil {
		return s, fmt.Errorf("reading %s/%s: %w", authNamespace, authConfigMap, err)
	}
	s.CA = []byte(cm.Data[keyCA])
	for key, into := range map[string]*[]string{keyNames: &s.AllowedNames, keyUser: &s.UserHeaders,
		keyGroup: &s.GroupHeaders, keyExtra: &s.ExtraPrefixes} {
		if raw := cm.Data[key]; raw != "" {
			if err := json.Unmarshal([]byte(raw), into); err != nil {
				return s, fmt.Errorf("%s in %s/%s: %w", key, authNamespace, authConfigMap, err)
			}
		}
	}
	return s, nil
}

// loadFrontProxy reads the front-proxy settings into front now and every
// minute after (the CA can rotate). Until they are read and usable the
// read API refuses every request; the tenants' write path is not affected.
func loadFrontProxy(ctx context.Context, cs kubernetes.Interface, front *monitoring.FrontProxy) {
	load := func() {
		s, err := frontProxySettings(ctx, cs)
		if err == nil {
			err = front.Set(s)
		}
		if err != nil {
			slog.Error("read API: front-proxy settings not loaded, the read API refuses requests until they are", "error", err)
		}
	}
	load()
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				load()
			}
		}
	}()
}

// tenantIDs finds a Tenant's Mimir tenant id in a cache of the Tenants
// the gateway watches; empty while the tenant has no managed monitoring.
func tenantIDs(ctx context.Context, cfg *rest.Config) (monitoring.TenantIDs, error) {
	scheme := runtime.NewScheme()
	if err := kurnikv1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	c, err := cache.New(cfg, cache.Options{Scheme: scheme})
	if err != nil {
		return nil, err
	}
	// The Tenant informer starts on the first read, so a gateway started
	// before the Tenant CRD exists still runs (its reads fail until then).
	go func() {
		if err := c.Start(ctx); err != nil {
			slog.Error("read API: Tenant cache stopped", "error", err)
		}
	}()
	return func(ctx context.Context, name string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		var t kurnikv1.Tenant
		if err := c.Get(ctx, client.ObjectKey{Name: name}, &t); apierrors.IsNotFound(err) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		if !monitoring.Enabled(&t) {
			return "", nil
		}
		return monitoring.TenantID(&t), nil
	}, nil
}

// accessReviews authorizes a caller with a SubjectAccessReview.
func accessReviews(cs kubernetes.Interface) monitoring.Authorizer {
	return func(ctx context.Context, c monitoring.Caller, tenant string) (bool, string, error) {
		extra := map[string]authorizationv1.ExtraValue{}
		for k, v := range c.Extra {
			extra[k] = v
		}
		sar := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
			User: c.User, Groups: c.Groups, Extra: extra,
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Group: monitoring.APIGroup, Version: monitoring.APIVersion,
				Resource: "tenants", Subresource: "prometheus", Name: tenant, Verb: "get",
			},
		}}
		got, err := cs.AuthorizationV1().SubjectAccessReviews().Create(ctx, sar, metav1.CreateOptions{})
		if err != nil {
			return false, "", err
		}
		return got.Status.Allowed && !got.Status.Denied, got.Status.Reason, nil
	}
}

// readAPIServer is the read API's listener. It asks every client for a
// certificate and lets the handler check it is the API server's.
func readAPIServer(ctx context.Context, cs kubernetes.Interface, cfg *rest.Config, addr string, up *url.URL,
	certs *certLoader) (*http.Server, error) {
	front := &monitoring.FrontProxy{}
	loadFrontProxy(ctx, cs, front)
	ids, err := tenantIDs(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &http.Server{
		Addr: addr,
		Handler: monitoring.NewAPI(up, front, ids,
			monitoring.CachedAuthorizer(accessReviews(cs), 10*time.Second, 10*time.Second, time.Now)),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.get,
			ClientAuth: tls.RequestClientCert},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      3 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}, nil
}
