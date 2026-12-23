# 0040 Sign-in to workload clusters that ends

Status: accepted. Decided by the product owner on 2026-12-23 (all points of section 9 of
[proposal 0007](../proposals/0007-oidc-kubeconfig.md), as recommended).

## Context

Owners sign in to their clusters through the installation's identity provider
([0025](0025-oidc-for-workload-clusters.md)). There was no command for the kubeconfig, nothing limited how long
a token is good for, and administrators copied a kubeconfig that is valid for a year (issue 117).

## Decision

- **Sign-in only through the provider.** kurnik issues no tokens to owners and runs no proxy.
  `kurnik kubeconfig` and the console write the same file, which holds no secret.
- **The cluster enforces a limit** on the lifetime of a token: 24 hours by default, which is also the most;
  the docs recommend one hour. It needs a new release of both classes.
- **A client ID per tenant,** optional: `Tenant.spec.oidcClientID`, an addition to the public API. While a
  cluster uses the installation's issuer, its variable `oidc` is the platform's: an owner can change neither
  the client ID nor the limit. An owner may still choose a provider of their own, and `kurnik kubeconfig`
  asks before it uses one.
- **The administrator's way in** is `kurnik kubeconfig --admin`: a client certificate for one hour by default
  and a day at most.
- **Until the console runs in the management cluster** (issue 113), the administrator hands the file to the
  owners.

## Consequences

- Existing `standard` clusters get the limit when they move to the new release; the operator then writes the
  present settings into them. Hosted clusters cannot move yet, so existing ones get no limit.
- An administrator's change of `oidc` on a running cluster keeps it marked as the platform's. On `standard` it
  replaces the control-plane nodes.
- This does not hold back an owner with bad intentions: a `cluster-admin` can make another way in that stays.
- If the management cluster ever trusts the provider, it needs a client ID that no workload cluster uses.
