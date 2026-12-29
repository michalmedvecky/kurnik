# 0048 Signing in to the console in the management cluster

Status: accepted. The product owner decided on 2026-12-29 that signing in to the web console with a browser
belongs to 0.2, off by default and turned on at installation. The rest follows from the console contract,
decisions [0025](0025-oidc-for-workload-clusters.md) and [0040](0040-sign-in-that-ends.md).

## Context

The specification (section 13a) wants tenants' owners to sign in to the console through OIDC. Until now the
console ran on a user's own machine with a kubeconfig of the management cluster (`kurnik console`), which owners
do not have. A console for them needs the management cluster's API server to accept the provider's tokens: that
is a new way into the management cluster.

## Decision

- **Opt-in.** `kurnik init --console-url` or `kurnik console install` turns it on. Without them the management
  cluster's API server trusts no provider, and no console runs. `kurnik console uninstall` turns it off.
- **A client ID of its own.** The API server accepts only tokens issued for the console's client. That client ID
  is never the installation's for workload clusters, nor a tenant's `oidcClientID`: a token for a cluster is good
  only in the tenant's own clusters. `kurnik` refuses such a setting, and when a tenant takes the
  console's client ID later, its clusters are not granted or moved, nor given that client ID by their owners.
- **Names have the prefix `oidc:`**, as in workload clusters, so a token never names a built-in identity such as
  `system:masters`. While the console is on, the operator binds each owner of a tenant under both names,
  `team-a-admins` and `oidc:team-a-admins`. The first stays for certificates and impersonation.
- **The provider's claims are trusted**, as for workload clusters. The limit on a token's life of decision 0040
  holds here too.
- **Administrators get a limited role**, `kurnik:console-admin`, and only when `--console-admin-group` names a
  group. It changes every `Tenant`, as the console contract gives administrators, and in the tenants' namespaces,
  where the webhooks guard clusters, it has an owner's rights. It reads no Secrets of the management cluster, so
  no Proxmox token. Who decides on `spec.owners` can make themselves an owner of any tenant, and so
  `cluster-admin` in its clusters: this is a group for the platform's administrators, not for helpers.
- **The console has no right of its own.** Its service account has no binding. Headlamp sends each request with the
  token of the person who signed in, which it keeps in an `HttpOnly`, `Secure`, `SameSite=Strict` cookie. The API
  server stays unreachable from outside; the console proxies to it.
- **The API server learns of the provider from an authentication file** (`--authentication-config`), like hosted
  API servers. `kurnik` writes it to the kind node and edits the API server's static manifest, since kubeadm does
  not run there again. The file's hash stands in an annotation, so that a new file restarts the API server and
  the same file does not. If it does not come up, `kurnik` puts the old manifest back. `kurnik restore` writes the
  file again: an etcd backup does not hold it.
- **One replica.** Headlamp keeps a sign-in under way and refresh tokens in memory.
- **Port 30444** of the management host, published by every new kind cluster, whether or not the console is on:
  kind cannot add a port later.

## Consequences

- With the console on, everybody at the provider who may use its client can reach the management cluster's API
  through the console, as an authenticated user without rights. What `system:authenticated` can read there is
  open to them: the API's own description, and nothing of a tenant.
- Whoever administers the provider can become an owner of any tenant or a console administrator.
- A management cluster made before this change must be made again from a backup to get the port.
- The first installation restarts the API server for about a minute.
- A change of the console's version ends the sessions.
