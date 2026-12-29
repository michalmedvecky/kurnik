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
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strconv"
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

	versionV1beta2                    = "v1beta2"
	versionV1alpha1                   = "v1alpha1"
	versionV1alpha2                   = "v1alpha2"
	labelInstance                     = "app.kubernetes.io/instance"
	labelAppName                      = "app.kubernetes.io/name"
	capabilityAll   corev1.Capability = "ALL"
	nameEtcd                          = "etcd"
)

var reInstallationID = regexp.MustCompile(`^[a-z0-9]{5}$`)

// Installation is what every reconcile needs to know about this installation.
type Installation struct {
	ID string
	// OIDC is the installation's identity provider, or nil.
	OIDC *OIDC
	// OIDCIssuer is the issuer as it is set, also when OIDCErr is.
	OIDCIssuer string
	// OIDCErr says why the identity provider's settings cannot be used. It
	// stops new grants, not the rest of the operator (a tenant's deletion,
	// for one).
	OIDCErr error
	// HostedAddress is where tenant networks reach the ports of hosted control
	// planes; empty when kurnik init ran without --hosted.
	HostedAddress string
	// ConsoleClientID is the client of the web console at the identity
	// provider. Set, the management cluster's API server accepts the provider's
	// tokens for this client, and only for it (decision 0048); empty when the
	// console is not installed.
	ConsoleClientID string
	// ConsoleAdminGroup is the group at the identity provider that manages
	// every tenant in the web console, or empty.
	ConsoleAdminGroup string
}

// OIDC is the identity provider workload clusters trust (console contract
// C7). The operator gives it to every new cluster as the class variable oidc.
type OIDC struct {
	IssuerURL     string
	ClientID      string
	UsernameClaim string
	GroupsClaim   string
	// Scopes are what a sign-in asks for next to openid, separated by spaces;
	// empty means DefaultOIDCScopes.
	Scopes string
	// MaxTokenLifetimeMinutes is the longest life of a token that a cluster
	// accepts, counted from its issue to its end.
	MaxTokenLifetimeMinutes int64
	// CA is the PEM certificate the issuer's TLS certificate chains to, when
	// it is not a public one.
	CA string
}

// OIDCPrefix starts every user and group name a workload cluster takes
// from the identity provider, so no token can name a built-in group such as
// system:masters (decision 0025).
const OIDCPrefix = "oidc:"

// DefaultOIDCScopes put the e-mail and the groups into a token.
const DefaultOIDCScopes = "email groups"

// KeyHostedAddress is the installation ConfigMap's key for HostedAddress.
const KeyHostedAddress = "hostedAddress"

// Keys of the installation ConfigMap that configure OIDC.
const (
	KeyOIDCIssuerURL     = "oidcIssuerURL"
	KeyOIDCClientID      = "oidcClientID"
	KeyOIDCUsernameClaim = "oidcUsernameClaim"
	KeyOIDCGroupsClaim   = "oidcGroupsClaim"
	KeyOIDCCA            = "oidcCA"
	KeyOIDCScopes        = "oidcScopes"
	KeyOIDCMaxLifetime   = "oidcMaxTokenLifetimeMinutes"
)

// Keys of the installation ConfigMap that configure the web console in the
// management cluster (decision 0048).
const (
	KeyConsoleURL        = "consoleURL"
	KeyConsoleClientID   = "consoleClientID"
	KeyConsoleAdminGroup = "consoleAdminGroup"
)

// Limits of MaxTokenLifetimeMinutes, as in the classes' schema (decision
// 0040). The longest is also the default, there and here.
const (
	MinTokenLifetimeMinutes = 5
	MaxTokenLifetimeMinutes = 24 * 60
)

// VariableOIDC is the class variable with a cluster's identity provider, and
// FieldTokenLifetime its field with the limit, which older classes lack.
const (
	VariableOIDC       = "oidc"
	FieldTokenLifetime = "maxTokenLifetimeMinutes"
)

// ForTenant is the provider as the tenant's clusters use it.
func (o OIDC) ForTenant(t *kurnikv1.Tenant) OIDC {
	o.ClientID = cmp.Or(t.Spec.OIDCClientID, o.ClientID)
	return o
}

// SharesConsoleClient says why the tenant's clusters may not use the client ID
// the Tenant names, or "". A token for a cluster is good only in the tenant's own
// clusters, so it must not be good in the management cluster either.
func (i Installation) SharesConsoleClient(t *kurnikv1.Tenant) string {
	if i.ConsoleClientID == "" || t.Spec.OIDCClientID != i.ConsoleClientID {
		return ""
	}
	return fmt.Sprintf("oidcClientID of tenant %s is %q, the client of the web console; a platform administrator gives "+
		"the tenant another one", t.Name, i.ConsoleClientID)
}

// Variable is the value of the class variable oidc. The limit is only for a
// class that knows it: Cluster API refuses a cluster with an unknown field.
func (o OIDC) Variable(limit bool) map[string]any {
	v := map[string]any{"issuerURL": o.IssuerURL, "clientID": o.ClientID,
		"usernameClaim": o.UsernameClaim, "groupsClaim": o.GroupsClaim,
		"usernamePrefix": OIDCPrefix, "groupsPrefix": OIDCPrefix}
	if o.CA != "" {
		v["ca"] = o.CA
	}
	if limit {
		v[FieldTokenLifetime] = o.MaxTokenLifetimeMinutes
	}
	return v
}

func readOIDC(data map[string]string) (*OIDC, error) {
	issuer, clientID := data[KeyOIDCIssuerURL], data[KeyOIDCClientID]
	if issuer == "" && clientID == "" {
		return nil, nil
	}
	if !strings.HasPrefix(issuer, "https://") || clientID == "" {
		return nil, fmt.Errorf("ConfigMap %s/%s: %s must be an https:// URL and %s must be set, or neither",
			SystemNamespace, InstallationConfigMap, KeyOIDCIssuerURL, KeyOIDCClientID)
	}
	if clientID == data[KeyConsoleClientID] {
		return nil, fmt.Errorf("ConfigMap %s/%s: %s and %s are both %q; the web console needs a client of its own",
			SystemNamespace, InstallationConfigMap, KeyOIDCClientID, KeyConsoleClientID, clientID)
	}
	o := &OIDC{IssuerURL: issuer, ClientID: clientID, UsernameClaim: data[KeyOIDCUsernameClaim],
		GroupsClaim: data[KeyOIDCGroupsClaim], CA: data[KeyOIDCCA], Scopes: data[KeyOIDCScopes]}
	if o.UsernameClaim == "" {
		o.UsernameClaim = "email"
	}
	if o.GroupsClaim == "" {
		o.GroupsClaim = "groups"
	}
	o.MaxTokenLifetimeMinutes = MaxTokenLifetimeMinutes
	if s := data[KeyOIDCMaxLifetime]; s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < MinTokenLifetimeMinutes || n > MaxTokenLifetimeMinutes {
			return nil, fmt.Errorf("ConfigMap %s/%s: %s is %q; it must be a whole number from %d to %d",
				SystemNamespace, InstallationConfigMap, KeyOIDCMaxLifetime, s, MinTokenLifetimeMinutes, MaxTokenLifetimeMinutes)
		}
		o.MaxTokenLifetimeMinutes = n
	}
	return o, nil
}

// Prefix of every Proxmox object of the installation.
func (i Installation) Prefix() string { return "kurnik-" + i.ID + "-" }

// VnetPrefix starts every vnet of the installation.
func (i Installation) VnetPrefix() string { return "k" + i.ID[:3] }

// ReadInstallation reads the installation's settings.
func ReadInstallation(ctx context.Context, c client.Reader) (Installation, error) {
	return readInstallation(ctx, c)
}

func readInstallation(ctx context.Context, c client.Reader) (Installation, error) {
	var cm corev1.ConfigMap
	if err := c.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: InstallationConfigMap}, &cm); err != nil {
		return Installation{}, fmt.Errorf("reading the installation ID from ConfigMap %s/%s: %w", SystemNamespace, InstallationConfigMap, err)
	}
	id := cm.Data["id"]
	if !reInstallationID.MatchString(id) {
		return Installation{}, fmt.Errorf("ConfigMap %s/%s: id %q is not five lower-case letters and digits", SystemNamespace, InstallationConfigMap, id)
	}
	o, err := readOIDC(cm.Data)
	return Installation{ID: id, OIDC: o, OIDCIssuer: cm.Data[KeyOIDCIssuerURL], OIDCErr: err,
		HostedAddress: cm.Data[KeyHostedAddress], ConsoleClientID: cm.Data[KeyConsoleClientID],
		ConsoleAdminGroup: cm.Data[KeyConsoleAdminGroup]}, nil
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
	}
	return proxmox.NewClient(strings.TrimRight(env.Spec.Endpoint.URLs[0], "/"), token, secret,
		[]byte(env.Spec.Endpoint.CABundle), env.Spec.Endpoint.InsecureSkipVerify, g)
}
