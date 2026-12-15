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

// Package controller holds the tenant operator's reconcilers.
package controller

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

const (
	// SystemNamespace is where kurnik itself lives.
	SystemNamespace = "kurnik-system"
	// InstallationConfigMap holds the installation ID (key "id").
	InstallationConfigMap = "kurnik-installation"
	// LabelTenant marks everything that belongs to a tenant.
	LabelTenant = "kurnik.run/tenant"
	// LabelAddonSet selects the add-on set of a cluster's class release.
	LabelAddonSet = "kurnik.run/addon-set"
	// FinalizerProxmox keeps a Tenant until its Proxmox objects are gone.
	FinalizerProxmox = "kurnik.run/proxmox-cleanup"
	// LabelClusterName is Cluster API's label for a cluster's objects.
	LabelClusterName = "cluster.x-k8s.io/cluster-name"

	valueTrue   = "true"
	kindCluster = "Cluster"
	groupIPAM   = "ipam.cluster.x-k8s.io"
	groupCAPI   = "cluster.x-k8s.io"

	versionV1beta2 = "v1beta2"
)

var reInstallationID = regexp.MustCompile(`^[a-z0-9]{5}$`)

// Installation is what every reconcile needs to know about this installation.
type Installation struct {
	ID string
}

// Prefix of every Proxmox object of the installation.
func (i Installation) Prefix() string { return "kurnik-" + i.ID + "-" }

// VnetPrefix starts every vnet of the installation.
func (i Installation) VnetPrefix() string { return "k" + i.ID[:3] }

func readInstallation(ctx context.Context, c client.Client) (Installation, error) {
	var cm corev1.ConfigMap
	if err := c.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: InstallationConfigMap}, &cm); err != nil {
		return Installation{}, fmt.Errorf("reading the installation ID from ConfigMap %s/%s: %w", SystemNamespace, InstallationConfigMap, err)
	}
	id := cm.Data["id"]
	if !reInstallationID.MatchString(id) {
		return Installation{}, fmt.Errorf("ConfigMap %s/%s: id %q is not five lower-case letters and digits", SystemNamespace, InstallationConfigMap, id)
	}
	return Installation{ID: id}, nil
}

// platformClient returns a Proxmox client with the platform token of env,
// fenced by the installation's guard.
func platformClient(ctx context.Context, c client.Client, inst Installation, env *kurnikv1.ProxmoxEnvironment, bridges []string) (*proxmox.Client, error) {
	var sec corev1.Secret
	if err := c.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: env.Spec.CredentialsRef.Name}, &sec); err != nil {
		return nil, fmt.Errorf("platform token Secret %s/%s: %w", SystemNamespace, env.Spec.CredentialsRef.Name, err)
	}
	token, secret := string(sec.Data["token"]), string(sec.Data["secret"])
	if token == "" || secret == "" {
		return nil, fmt.Errorf("platform token Secret %s/%s needs the keys token and secret", SystemNamespace, env.Spec.CredentialsRef.Name)
	}
	g := &proxmox.Guard{
		Prefix:        inst.Prefix(),
		VnetPrefix:    inst.VnetPrefix(),
		Zone:          env.Spec.Network.Zone,
		VMIDMin:       env.Spec.VMIDRange.Start,
		VMIDMax:       env.Spec.VMIDRange.End,
		SharedStorage: env.Spec.Storage,
		TemplatePool:  env.Spec.TemplatePool,
		Bridges:       bridges,
		AuditRole:     proxmox.AuditRole(inst.Prefix()),
	}
	return proxmox.NewClient(strings.TrimRight(env.Spec.Endpoint.URLs[0], "/"), token, secret,
		[]byte(env.Spec.Endpoint.CABundle), env.Spec.Endpoint.InsecureSkipVerify, g)
}
