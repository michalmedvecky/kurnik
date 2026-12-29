# 0025 OIDC for workload clusters

Status: accepted. Follows the product owner's decision of 2026-12-16 on console contract C7. Extended by [0040](0040-sign-in-that-ends.md): a limit on tokens, a client ID per tenant. The management cluster has a client ID of its own, [0048](0048-console-sign-in.md).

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
  identity such as `system:masters`. The class refuses an empty prefix and one starting with
  `system`, also on a cluster that sets its own `oidc`. An owner `group:team-a-admins` is the
  group `oidc:team-a-admins` in the workload cluster.
- **The provider's claims are trusted.** Every tenant's clusters trust the same provider, so
  tenant isolation rests on it: the username and groups claims must be set by the provider's
  administrator, never by its users. A user who can put `team-a-admins` into their own groups
  claim is `cluster-admin` in every cluster of tenant `team-a`. The install docs say so next to
  `--oidc-*`.
- **Owners' binding.** Each tenant namespace has a `ClusterResourceSet` `kurnik-owners` with the
  strategy `Reconcile`. It selects the tenant's granted clusters by the label
  `kurnik.run/tenant` and applies the ClusterRoleBinding `kurnik:tenant-owners` to
  `cluster-admin`. This is Cluster API's own mechanism, so kurnik writes nothing into workload
  clusters itself. Without an identity provider no new binding is made; what Cluster API
  already applied stays in the clusters, which keep trusting the provider until their `oidc`
  changes.
- **Kept on apply.** The operator marks an `oidc` it set with the annotation `kurnik.run/oidc:
  platform`. When a client-side apply of the owner's file drops the variable, the webhook puts
  it back, as it does with `kurnik`; otherwise the control plane would roll without sign-in.
  An owner who replaces it with their own `oidc` takes it over: the mark goes, and their
  variable is theirs to change or drop. An owner opts out of the installation's provider only
  by setting their own.
- **Access ConfigMap.** `<cluster>-access` holds `server`, `ca.crt` and, when the cluster trusts
  a provider, `oidcIssuerURL` and `oidcClientID`. Owners may read ConfigMaps in their
  namespace, so nothing kurnik or an add-on puts there may hold a secret; secrets go in
  Secrets.

## Consequences

- A cluster that sets its own `oidc` trusts its own provider, and the `oidc:` binding means
  whatever that provider calls its users. Owners cannot read the admin kubeconfig, so a
  platform administrator hands it over to grant access in such a cluster. The access ConfigMap
  shows the cluster's own issuer; a console should mark one that is not the installation's.
- The provider's settings are checked where they are used: a wrong setting stops new grants,
  with the reason `IdentityProviderInvalid`, not the rest of the operator.
- Clusters created before the provider was configured keep the admin kubeconfig only, until
  their owner adds the variable.
- The workload cluster's API server must reach the issuer.
