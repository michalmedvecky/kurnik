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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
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
)

// loadFrontProxy reads the API server's front-proxy CA and allowed names
// into front, then again every minute (the CA can rotate).
func loadFrontProxy(ctx context.Context, cs kubernetes.Interface, front *monitoring.FrontProxy) error {
	load := func() error {
		cm, err := cs.CoreV1().ConfigMaps(authNamespace).Get(ctx, authConfigMap, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("reading %s/%s: %w", authNamespace, authConfigMap, err)
		}
		var names []string
		if raw := cm.Data[keyNames]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &names); err != nil {
				return fmt.Errorf("%s in %s/%s: %w", keyNames, authNamespace, authConfigMap, err)
			}
		}
		if !front.Set([]byte(cm.Data[keyCA]), names) {
			return fmt.Errorf("%s/%s has no %s: the API server has no front proxy configured",
				authNamespace, authConfigMap, keyCA)
		}
		return nil
	}
	if err := load(); err != nil {
		return err
	}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := load(); err != nil {
					slog.Warn("front-proxy settings not reloaded", "error", err)
				}
			}
		}
	}()
	return nil
}

// tenantIDs looks a Tenant up for each read: the Mimir tenant id is the
// Tenant's name and UID (as the operator's MonitoringTenantID), and empty
// while the tenant has no managed monitoring.
func tenantIDs(cfg *rest.Config) (monitoring.TenantIDs, error) {
	scheme := runtime.NewScheme()
	if err := kurnikv1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	cl, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, name string) (string, error) {
		var t kurnikv1.Tenant
		if err := cl.Get(ctx, client.ObjectKey{Name: name}, &t); apierrors.IsNotFound(err) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		series := t.Spec.Quota.Metrics.ActiveSeries
		if !t.DeletionTimestamp.IsZero() || t.UID == "" || series == nil || *series <= 0 {
			return "", nil
		}
		return t.Name + "_" + string(t.UID), nil
	}, nil
}

// readAPIServer is the read API's listener. It asks every client for a
// certificate and lets the handler check it is the API server's.
func readAPIServer(ctx context.Context, cs kubernetes.Interface, cfg *rest.Config, addr string, up *url.URL,
	certs *certLoader) (*http.Server, error) {
	front := &monitoring.FrontProxy{}
	if err := loadFrontProxy(ctx, cs, front); err != nil {
		return nil, err
	}
	ids, err := tenantIDs(cfg)
	if err != nil {
		return nil, err
	}
	return &http.Server{
		Addr:    addr,
		Handler: monitoring.NewAPI(up, front, ids),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.get,
			ClientAuth: tls.RequestClientCert},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      3 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}, nil
}
