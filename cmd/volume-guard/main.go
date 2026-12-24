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

// Command volume-guard is kurnik's volume guard (decision 0011). It listens
// where the CSI sidecars expect the CSI controller, checks each call against
// the cluster's policy, and passes it to the controller on another socket
// that only the two share.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

func main() {
	if err := run(); err != nil {
		slog.Error("volume guard stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "/csi/csi.sock", "unix socket the CSI sidecars call")
	upstream := flag.String("upstream", "unix:///plugin/csi.sock", "address of the CSI controller")
	vmid := flag.Int("controller-vmid", 0, "the cluster's controller VMID; its volumes are named vm-<vmid>-...")
	storages := flag.String("storages", "", "comma-separated Proxmox storages of the cluster's tenant")
	tenant := flag.String("tenant", "", "the cluster's tenant, whose quota diskGiB bounds its volumes")
	controllers := flag.String("controller-vmids", "", "the tenant's controller VMIDs, start-end")
	nodes := flag.String("nodes", "", "comma-separated Proxmox nodes to read volumes from")
	pxConfig := flag.String("proxmox-config", "/etc/proxmox/config.yaml",
		"the CSI plugin's config, for read access to Proxmox")
	namespace := flag.String("namespace", "", "the tenant namespace, where the guard asks kurnik to delete volumes")
	cluster := flag.String("cluster", "", "the cluster whose guard this is")
	clusterUID := flag.String("cluster-uid", "", "the UID of that Cluster")
	flag.Parse()
	p := volumeguard.Policy{VMID: *vmid}
	p.Storages = list(*storages)
	if err := p.Validate(); err != nil {
		return err
	}
	q, k8s, err := newQuota(*tenant, *controllers, list(*nodes), p.Storages, *pxConfig)
	if err != nil {
		return err
	}
	if *namespace == "" || *cluster == "" || *clusterUID == "" {
		return errors.New("--namespace, --cluster and --cluster-uid must be set")
	}
	del := &volumeguard.Deletions{K8s: k8s, Namespace: *namespace, Cluster: *cluster, ClusterUID: *clusterUID,
		Nodes: list(*nodes), Exists: q.Exists}
	kept := &volumeguard.Retained{K8s: k8s, Namespace: *namespace, ClusterUID: *clusterUID, Controllers: q.Controllers,
		Proxmox: q.Proxmox, Exists: q.Exists}
	conn, err := grpc.NewClient(*upstream, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("CSI controller at %s: %w", *upstream, err)
	}
	defer func() { _ = conn.Close() }()
	if err := os.Remove(*listen); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lis, err := net.Listen("unix", *listen)
	if err != nil {
		return err
	}
	srv := grpc.NewServer(grpc.UnaryInterceptor(logRefusals))
	csi.RegisterIdentityServer(srv, &volumeguard.Identity{Next: csi.NewIdentityClient(conn)})
	csi.RegisterControllerServer(srv, &volumeguard.Controller{Policy: p, Quota: q, Deleter: del, Retained: kept,
		Next: csi.NewControllerClient(conn)})
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		srv.GracefulStop()
	}()
	slog.Info("volume guard listening", "listen", *listen, "upstream", *upstream, "vmid", p.VMID, "storages", p.Storages)
	return srv.Serve(lis)
}

// logRefusals logs each call the guard refuses, so an admin sees attempts.
func logRefusals(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
	resp, err := h(ctx, req)
	if err != nil {
		slog.Warn("call failed", "method", info.FullMethod, "error", err)
	}
	return resp, err
}

func list(s string) []string {
	var out []string
	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// newQuota reads the tenant through the API server, with the guard's own
// service account, and Proxmox with the CSI plugin's token, read only. It
// returns the API client too.
func newQuota(tenant, controllers string, nodes, storages []string,
	pxConfig string) (*volumeguard.Quota, client.Client, error) {
	var rng kurnikv1.Range
	_, err := fmt.Sscanf(controllers, "%d-%d", &rng.Start, &rng.End)
	if err != nil || rng.Start <= 0 || rng.End < rng.Start {
		return nil, nil, fmt.Errorf("--controller-vmids %q is not a range start-end", controllers)
	}
	if tenant == "" || len(nodes) == 0 {
		return nil, nil, errors.New("--tenant and --nodes must be set")
	}
	b, err := os.ReadFile(pxConfig)
	if err != nil {
		return nil, nil, err
	}
	var conf struct {
		Clusters []struct {
			URL         string `json:"url"`
			Insecure    bool   `json:"insecure"`
			TokenID     string `json:"token_id"`
			TokenSecret string `json:"token_secret"`
		} `json:"clusters"`
	}
	if err := yaml.Unmarshal(b, &conf); err != nil || len(conf.Clusters) != 1 {
		return nil, nil, fmt.Errorf("%s: want one Proxmox cluster: %v", pxConfig, err)
	}
	c := conf.Clusters[0]
	// No guard: this client refuses every change.
	px, err := proxmox.NewClient(strings.TrimSuffix(strings.TrimRight(c.URL, "/"), "/api2/json"),
		c.TokenID, c.TokenSecret, nil, c.Insecure, nil)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, nil, err
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, nil, err
	}
	if err := kurnikv1.AddToScheme(scheme); err != nil {
		return nil, nil, err
	}
	k8s, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, err
	}
	return &volumeguard.Quota{Tenant: tenant, Controllers: rng, Nodes: nodes, Storages: storages,
		K8s: k8s, Proxmox: px}, k8s, nil
}
