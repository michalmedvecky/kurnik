# 0025 OIDC for workload clusters

Status: accepted. Follows the product owner's decision of 2026-12-16 on console contract C7.

## Context

Tenant owners need to sign in to their workload clusters without the admin kubeconfig, which
stays for break-glass use (spec 8). The product owner decided that the operator fills the class
variable `oidc` from the installation's identity provider, and that the owners' group gets
`cluster-admin` in the workload cluster. Three questions were left open:

- where the installation's identity provider is configured;
- what names a token gives inside a workload cluster;
- how the owners' binding reaches the cluster and stays in step with `Tenant.spec.owners`.

## Decision

- **Configuration.** `kurnik init --oidc-issuer-url URL --oidc-client-id ID` writes the provider
  into the installation ConfigMap `kurnik-system/kurnik-installation`. The optional settings are
  `--oidc-username-claim` (default `email`), `--oidc-groups-claim` (default `groups`) and
  `--oidc-ca-file`, for an issuer whose certificate is not public.
- **New clusters only.** The operator sets `oidc` when it grants a cluster that does not set the
  variable itself. A running cluster is never changed, because a new API server flag rolls its
  control plane.
- **Prefix `oidc:`.** User and group names from a token are prefixed with `oidc:`, through the
  class defaults `usernamePrefix` and `groupsPrefix`. A token can then never name a built-in
  identity such as `system:masters`, even when the provider lets users choose their groups. An
  owner `group:team-a-admins` is the group `oidc:team-a-admins` in the workload cluster.
- **Owners' binding.** Each tenant namespace has a `ClusterResourceSet` `kurnik-owners` with the
  strategy `Reconcile`. It selects the tenant's granted clusters by the label
  `kurnik.run/tenant` and applies the ClusterRoleBinding `kurnik:tenant-owners` to
  `cluster-admin`. This is Cluster API's own mechanism, so kurnik writes nothing into workload
  clusters itself. Without an identity provider there is no binding.
- **Access ConfigMap.** `<cluster>-access` holds `server`, `ca.crt` and, when the cluster trusts
  a provider, `oidcIssuerURL` and `oidcClientID`. Owners may read ConfigMaps in their
  namespace, and the namespace holds no ConfigMap with a secret.

## Consequences

- A cluster that sets its own `oidc` trusts its own provider. Its owners grant access in it
  themselves, because the `oidc:` binding only matches the installation's provider when the
  prefixes are the defaults.
- Clusters created before the provider was configured keep the admin kubeconfig only, until
  their owner adds the variable.
- The workload cluster's API server must reach the issuer.
