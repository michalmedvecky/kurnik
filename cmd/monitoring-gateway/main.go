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

// Command monitoring-gateway is kurnik's monitoring gateway (decision 0031):
// it authenticates every request to Grafana Mimir with a token the tenant
// operator issued, sets the tenant from it and passes only the per-tenant
// paths. It reads the credentials from labelled Secrets of one namespace
// and follows their changes, so a new or revoked token counts at once.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

func main() {
	if err := run(); err != nil {
		slog.Error("monitoring gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", ":8443", "address of the HTTPS listener for tenants")
	health := flag.String("health", ":8081", "address of the plain HTTP listener for /healthz and /readyz")
	upstream := flag.String("upstream", "http://mimir:9009", "Mimir's HTTP address")
	namespace := flag.String("namespace", "kurnik-monitoring-credentials", "namespace of the credential Secrets")
	certFile := flag.String("tls-cert-file", "/etc/gateway/tls/tls.crt", "serving certificate, PEM; reread on change")
	keyFile := flag.String("tls-key-file", "/etc/gateway/tls/tls.key", "its key, PEM")
	apiListen := flag.String("api-listen", "",
		"address of the HTTPS listener for the read API "+monitoring.APIGroup+" (an aggregated Kubernetes API); empty: off")
	flag.Parse()
	up, err := url.Parse(*upstream)
	if err != nil || up.Scheme == "" || up.Host == "" {
		return fmt.Errorf("--upstream %q is not a URL", *upstream)
	}
	if *namespace == "" {
		return errors.New("--namespace must be set")
	}
	certs := &certLoader{cert: *certFile, key: *keyFile}
	if _, err := certs.get(nil); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg := ctrl.GetConfigOrDie()
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	creds := &monitoring.Credentials{}
	useCredentials := func(list []*corev1.Secret) (int, []string) {
		m, skipped := monitoring.FromSecrets(list)
		creds.Set(m)
		return len(m), skipped
	}
	synced, err := watchSecrets(ctx, cs, *namespace, monitoring.LabelCredential, useCredentials)
	if err != nil {
		return err
	}
	downloads := monitoring.NewDownloads()
	useDownloads := func(list []*corev1.Secret) (int, []string) {
		skipped := downloads.Set(list)
		return len(list) - len(skipped), skipped
	}
	if _, err := watchSecrets(ctx, cs, *namespace, monitoring.LabelDownload, useDownloads); err != nil {
		return err
	}
	gateway := monitoring.New(up, creds)
	gateway.Downloads = downloads
	gateway.Ready = synced

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !synced() {
			http.Error(w, "credentials not loaded yet", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	healthSrv := &http.Server{Addr: *health, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           gateway,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.get},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	errs := make(chan error, 3)
	go func() { errs <- healthSrv.ListenAndServe() }()
	go func() { errs <- srv.ListenAndServeTLS("", "") }()
	var apiSrv *http.Server
	if *apiListen != "" {
		if apiSrv, err = readAPIServer(ctx, cs, cfg, *apiListen, up, certs); err != nil {
			return err
		}
		go func() { errs <- apiSrv.ListenAndServeTLS("", "") }()
		slog.Info("read API listening", "address", *apiListen)
	}
	slog.Info("monitoring gateway listening", "address", *listen, "upstream", up.String(), "namespace", *namespace)
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = healthSrv.Shutdown(shutdown)
	if apiSrv != nil {
		_ = apiSrv.Shutdown(shutdown)
	}
	return srv.Shutdown(shutdown)
}

// watchSecrets calls use with all Secrets of namespace that have the label,
// at the start and when one changes. use returns how many it took and the
// names of those it did not. watchSecrets returns whether the first list is in.
func watchSecrets(ctx context.Context, cs kubernetes.Interface, namespace, label string,
	use func([]*corev1.Secret) (int, []string)) (func() bool, error) {
	sel := labels.Set{label: "true"}.AsSelector().String()
	f := informers.NewSharedInformerFactoryWithOptions(cs, 10*time.Minute, informers.WithNamespace(namespace),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = sel }))
	inf := f.Core().V1().Secrets()
	var mu sync.Mutex
	reload := func() {
		mu.Lock()
		defer mu.Unlock()
		list, err := inf.Lister().Secrets(namespace).List(labels.Everything())
		if err != nil {
			slog.Error("listing Secrets", "label", label, "error", err)
			return
		}
		n, skipped := use(list)
		if len(skipped) > 0 {
			slog.Warn("Secrets skipped: not well-formed, or a token claimed twice", "label", label, "secrets", skipped)
		}
		slog.Info("Secrets loaded", "label", label, "count", n)
	}
	h := cache.ResourceEventHandlerFuncs{
		AddFunc: func(any) { reload() },
		// A resync brings every Secret again unchanged: nothing to do.
		UpdateFunc: func(o, n any) {
			before, ok1 := o.(*corev1.Secret)
			after, ok2 := n.(*corev1.Secret)
			if !ok1 || !ok2 || before.ResourceVersion != after.ResourceVersion {
				reload()
			}
		},
		DeleteFunc: func(any) { reload() },
	}
	if _, err := inf.Informer().AddEventHandler(h); err != nil {
		return nil, err
	}
	f.Start(ctx.Done())
	var once sync.Once
	var ready atomic.Bool
	return func() bool {
		if !ready.Load() && inf.Informer().HasSynced() {
			once.Do(reload)
			ready.Store(true)
		}
		return ready.Load()
	}, nil
}

// certLoader serves the certificate from files and reads them again when
// they change, as cert-manager renews them.
type certLoader struct {
	cert, key string
	mu        sync.Mutex
	loaded    *tls.Certificate
	modTime   time.Time
	checked   time.Time
}

func (c *certLoader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded != nil && time.Since(c.checked) < 30*time.Second {
		return c.loaded, nil
	}
	c.checked = time.Now()
	st, err := os.Stat(c.cert)
	if err != nil {
		if c.loaded != nil {
			return c.loaded, nil
		}
		return nil, err
	}
	if c.loaded != nil && st.ModTime().Equal(c.modTime) {
		return c.loaded, nil
	}
	pair, err := tls.LoadX509KeyPair(c.cert, c.key)
	if err != nil {
		if c.loaded != nil {
			slog.Error("reloading the serving certificate; keeping the old one", "error", err)
			return c.loaded, nil
		}
		return nil, err
	}
	c.loaded, c.modTime = &pair, st.ModTime()
	return c.loaded, nil
}
