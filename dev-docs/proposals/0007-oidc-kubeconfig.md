# Proposal 0007: kubeconfigs that sign in and end

Status: **accepted** by the product owner on 2026-12-23, all points of section 9
as recommended ([decision 0040](../decisions/0040-sign-in-that-ends.md)).
Built for class releases `standard-v0.7.0` and `hosted-v0.3.0`; where the text
below and the docs differ, the docs are right.

Date: 2026-12-22. Issue #117, release 0.3.

## 1. Summary

Sign-in with an identity provider already works in workload clusters
([decision 0025](../decisions/0025-oidc-for-workload-clusters.md)). Three
things are missing: a command that writes the kubeconfig, a limit on how long
a sign-in is good for, and a safe way in for the administrator that does not
last a year.

**Recommendation:**

- **`kurnik kubeconfig web --tenant team-a`** writes a kubeconfig without any
  secret in it. `kubectl` opens the browser, the person signs in, and the
  provider's token does the rest. The console's download gives the same file.
- **The cluster limits the token's life.** The next class releases refuse a
  token that was issued for longer than the limit: 24 hours, or less if the
  administrator says so. Below that the provider's own setting decides.
- **A client ID per tenant**, optional, so that a token is good only in the
  clusters of the tenant it was issued for (section 5).
- **`kurnik kubeconfig web --tenant team-a --admin`** gives the platform
  administrator a certificate for one hour, in place of the copy of Cluster
  API's kubeconfig, which is good for a year.

kurnik adds no server, no proxy and no token of its own.

## 2. What ends when

"A kubeconfig with a limited lifetime" can mean several things. With this
proposal the file itself does not expire, because there is nothing in it to
steal. The access does:

| What | Ends | Who decides |
| --- | --- | --- |
| The kubeconfig file | Never; it holds an address, two certificates that are public, and a client ID | |
| A token (sent with each request) | After its lifetime. The cluster refuses one issued for longer than its limit | Provider, and the cluster's limit |
| The session, in which `kubelogin` gets new tokens without the browser | When the provider says so. Some providers, such as Dex, start none unless asked for one (section 4); then the browser opens each time a token ends | Provider |
| Access of a person removed from the owners' group | At the latest when their current token ends | Provider: it puts the groups into the next token |
| Access of an owner removed from the `Tenant` | Once Cluster API has updated the role binding in the clusters | kurnik, as today |
| The administrator's certificate | After `--lifetime`, one hour by default, a day at most. It cannot be withdrawn earlier | Administrator |

**What it does not limit.** An owner is `cluster-admin`, and on the class
`standard` can become root on the control-plane nodes. While they have access
they can make themselves another way in that stays, such as a service account
with a token of its own. The limit protects against a lost laptop, a leaked
token and a forgotten colleague, not against an owner with bad intentions.
After such a person leaves, someone has to look at the cluster's role
bindings, or replace the cluster. The docs must say so.

## 3. Facts (checked 2026-12-22)

| Question | Finding | How checked |
| --- | --- | --- |
| Can the API server limit a token's life? | Yes, with a rule in its authentication file: `claims.exp - claims.iat <= 3600`. Not with the `--oidc-*` flags the class `standard` uses. The file is stable since Kubernetes 1.34; kurnik offers 1.36 and 1.37. | Source; run on 1.36.7 and 1.37.4 |
| Can both be used at once? | No, the API server does not start. A class release has to change from one to the other. | Run |
| Does a new limit replace nodes? | On class `standard` yes, the control-plane nodes, because the file is part of the node. Class `hosted` has the file already, written by the operator, and its API server reads a changed one by itself. | Run (without nodes); source |
| What does a person see whose token is refused? | Only `You must be logged in to the server`. The reason is in the API server's log. | Run |
| Does a client ID per tenant keep a token to the tenant's clusters? | Yes, a cluster with another client ID refused it. | Run |
| Does the kubeconfig of today work with a provider with a private certificate? | No. `kubelogin` does not know the certificate, and the access ConfigMap does not hold it. | Run |
| Do all providers know the scope `groups`? | No, it is not a standard one. Dex answers an unknown scope with an error, so sign-in fails. The scopes are fixed in the console today. | Run (Dex); source |
| How long do tokens live by default? | Dex 24 hours, Microsoft Entra ID 1 hour. | [Dex source](https://github.com/dexidp/dex/blob/v2.46.1/cmd/dex/serve.go), [Microsoft's docs](https://learn.microsoft.com/entra/identity-platform/configurable-token-lifetimes) |
| What is in the kubeconfig Cluster API makes? | A certificate of `system:masters` for one year. Only a new CA for the cluster withdraws it. Cluster API renews its own copy after half a year; copies that were handed out stay good. | Source, Cluster API 1.15 |

## 4. Sign-in for owners

```bash
kurnik kubeconfig web --tenant team-a --output web.kubeconfig
KUBECONFIG=web.kubeconfig kubectl get nodes     # opens the browser the first time
```

The command reads the ConfigMap `web-access`, as the console does. It needs
`kubectl` and the plugin
[kubelogin](https://github.com/int128/kubelogin); the file says how to get the
plugin when it is missing. Writing our own sign-in was not considered:
kubelogin does it well, with PKCE and without a client secret.

**`<cluster>-access` gets two keys** (contract C7): `oidcCA`, the provider's
certificate when it is not a public one, and `oidcScopes`, from a new option
`kurnik init --oidc-scopes` (default `email groups`, as today). The console
uses both. This repairs the two cases of section 3 in which sign-in fails, for
every cluster that uses the installation's provider, also existing ones. For a
cluster with a provider of its own the command has `--scopes`.

**How often the browser opens.** With a refresh token `kubelogin` renews the
token silently. Dex gives one only for the scope `offline_access`. kurnik does
not ask for it by default, because a refresh token lies on the laptop and can
live much longer than the limit. So with Dex and tokens of one hour the
browser opens every hour. An administrator who finds that too much adds the
scope with `--oidc-scopes` and sets the refresh token's life at the provider.

**The limit.** `kurnik init --oidc-max-token-lifetime 1h` (5 minutes to 24
hours, default 24 hours) goes into the variable `oidc` as
`maxTokenLifetimeMinutes`, and the API server gets the rule of section 3. Who
gets it:

| Cluster | Limit |
| --- | --- |
| New, on the next class releases | Yes |
| Existing `standard` | After it moves to that release ([0004](0004-class-moves.md)). The operator writes the present settings during the move, which it does not do today |
| New, on an older release | No, that class does not know the field. An owner can choose such a class while the installation offers it |
| Existing `hosted` | Not until hosted clusters can move (decision 0038 leaves that open) |

**Whose setting it is.** As long as a cluster uses the installation's issuer,
its `oidc` must be what the platform gave it: the webhook refuses an owner's
change to the limit or the client ID. An administrator can change both on a
running cluster, and the cluster stays marked as the platform's; today any
change by hand takes that mark away, and the owner's next `kubectl apply` would
then drop sign-in altogether. On `standard` such a change replaces the
control-plane nodes. An owner may still replace the provider with their own.

**A refusal that explains itself.** Because the person sees no reason, the
command has `--check`: it signs in, reads the token and says for example
"your provider issues tokens for 24 hours, this cluster accepts 1 hour; lower
the ID token lifetime of client `kubernetes` at your provider".

**How the file reaches an owner.** The management cluster does not trust the
identity provider, so most owners cannot read the ConfigMap. As the file has
no secret in it, the administrator can send it by mail or put it on a wiki.
That does until the console runs in the management cluster with sign-in
(#113), which needs its own security decision.

## 5. One client ID per tenant

Today all clusters of an installation expect tokens issued for the same client
ID. A token names the client it was issued for, so a tenant with a client of
its own at the provider gets tokens that are good in that tenant's clusters and
nowhere else:

```yaml
kind: Tenant
spec:
  oidcClientID: kubernetes-team-a     # optional; without it, the installation's
```

The administrator registers the client and sets the field. New clusters of the
tenant use it; a running one gets it as in section 4. The docs recommend it
wherever tenants do not trust each other, for both classes. Two checks belong
to it:

- the webhook refuses the installation's issuer with any other client ID than
  the tenant's (section 4);
- `kurnik kubeconfig` refuses a cluster whose provider is not the platform's,
  and names the provider, unless it is called with `--own-provider`. The
  console already shows a warning there.

The management cluster, if it ever trusts the provider (#113), needs a client
ID that no workload cluster uses.

## 6. The administrator's way in

```bash
kurnik kubeconfig web --tenant team-a --admin --lifetime 1h --output web.kubeconfig
```

The command signs a client certificate with the cluster's CA, which is a
Secret in the management cluster. So it needs the right to read that Secret
and gives no one more than they had. It works when the provider is down or the
installation has none. The certificate names the person as the management
cluster knows them, for example `kurnik:admin:kubernetes-admin`. That helps
once the classes write an audit log; the spec asks for one, but no class turns
it on yet.

The group is `system:masters`, as in Cluster API's file. A weaker group
depends on a role binding in the cluster, which an owner can delete, and this
is the way in for when things are broken. The price is that the certificate
cannot be withdrawn, hence the limit of a day.

This changes a habit, not a right. Whoever can read the tenant's Secrets can
still copy Cluster API's file or sign a longer certificate without `kurnik`.

Cluster API's own Secret `web-kubeconfig` stays, because its controllers use
it. The docs stop telling administrators to copy it.

## 7. Security

- **Better than today:** no need to copy a year-long file, a limit that the
  cluster enforces, tokens bound to a tenant by client ID.
- **Not weaker anywhere:** no new listener, no new right for the operator, no
  new secret stored.
- **The secret moves to the laptop's token cache.** `kubelogin` keeps the token
  and, if the provider gives one, the refresh token in `~/.kube/cache`, by
  default in plain files. The docs name the option for the system's keyring.
- **Who sets the limit can lock everyone out** of new clusters by asking for
  less than the provider gives. `--check` finds it and `--admin` still works.

## 8. Options not recommended, and the work

- **kurnik issues certificates to owners.** It would work without a provider
  and without kubelogin, but the operator would become an identity provider
  that has to check people and keep them out after they leave.
- **A proxy with its own tokens**, as Rancher has. The roadmap excludes it.
- **Tokens of a service account in the cluster.** They name no person and do
  not follow the owners' group.

| Step | Team | Size |
| --- | --- | --- |
| `kurnik kubeconfig` with `--admin`, `--check` and `--own-provider`, tests | 4 | 3 days |
| `<cluster>-access`: provider's CA and scopes; console uses them | 2, 4 | 2 days |
| Operator: `Tenant.spec.oidcClientID`, the limit (only where the class knows it), the hosted file, present settings during a move | 2 | 4 days |
| Webhook: the platform's `oidc` is the platform's; an administrator's change keeps the mark | 2 | 2 days |
| Class releases `standard` (the file) and `hosted` (the field) | 1 | 3 days |
| e2e: sign-in with the written file, refused token, two tenants, a foreign client ID, a move, the certificate ends | 5 | 4 days |
| Docs: provider setup, what ends when, someone leaves | 4 | 2 days |

About four person-weeks (an estimate). The first two rows need no class
release and help existing clusters at once.

**Done when** CI signs in with a kubeconfig that `kurnik` wrote, a token that
lives too long and a token of another tenant are refused, and the
administrator's certificate stops working on time.

## 9. Decisions for the product owner

Decided on 2026-12-23: yes to all five, as recommended.

1. **Sign-in only through the provider, with a limit that the cluster
   enforces?** Recommended: yes. No kurnik tokens and no proxy.
2. **Which limit by default?** Recommended: 24 hours, which is also the most
   that can be set; the docs recommend one hour. Dex (24 hours) and Entra ID
   (1 hour) work with it unchanged. The alternative is one hour, which is safer,
   but with Dex nobody could sign in until its setting is changed.
3. **A client ID per tenant, as the optional field
   `Tenant.spec.oidcClientID`, with the two checks of section 5?** It adds to
   the public API, and owners can no longer change the limit or client ID of
   the installation's provider. Recommended: yes. The alternative is to
   require one, which means work at the provider for each new tenant.
4. **The administrator's certificate, one hour by default and a day at
   most?** Recommended: yes. The alternative is to keep copying the file that is
   good for a year.
5. **Until #113, does the administrator hand the file to the owners?**
   Recommended: yes, it has no secret in it. The alternative is to let the
   management cluster trust the provider now, which is a larger change of who
   can reach it.

## 10. Evidence

The code is on the throwaway branch `claude/spike-oidc-kubeconfig`, which must
not be merged: the command `kurnik kubeconfig` without `--check`, and a class
patch with the authentication file.

**Local**, real API servers of Kubernetes 1.36.7 and 1.37.4 with the same
results, Dex 2.46.1 as the provider, kubelogin 1.36.5, `curl` in place of the
browser. No nodes.

| Case | Result |
| --- | --- |
| Token that lives 24 h, cluster with the flags of today | accepted |
| The same token, limit 1 h | refused; the reason is only in the API server's log |
| The same token, limit 24 h | accepted: the limit itself is allowed |
| The limit raised in the file of a running API server | the token accepted after 10 to 11 s |
| A token on a cluster that expects another client ID | refused; the cluster's own token accepted |
| `kurnik kubeconfig`, sign-in through the browser flow | works, with a provider whose certificate is private |
| 21 s later, tokens living 20 s, with the scope `offline_access` | the old token refused; `kubectl` got a new one without the browser |
| The same without that scope, the default | the browser is needed again |
| The owners' role binding removed | the next request refused |
| `--admin --lifetime 1m` | `system:masters` for a minute, then refused |
| The class patch, rendered by Cluster API 1.15's own code | the API server started with it and kept the limit |

**Nested Proxmox VE 9 in CI**, Kubernetes 1.36.7, one control-plane node and one
worker, Dex, [run](https://github.com/michalmedvecky/kurnik/actions/runs/51208694571).
The sign-in used a password instead of a browser.

| Case | Result |
| --- | --- |
| A cluster moved from `standard-v0.1.0` (flags) to a test release with the file | 8 min 12 s; the API silent for 20.5 s at most, a web application for 0.8 s; the cluster stayed marked as using the platform's provider |
| The owner signs in with the file from `kurnik kubeconfig` | `cluster-admin` |
| `--admin --lifetime 1m` | works, refused after its end |
| The limit set to one hour, Dex gives tokens of a day | the token refused; the control-plane node replaced, the worker kept; 2 min 47 s in all |

Not tested: a provider other than Dex, a browser (`curl` stood in for it), the class `hosted`,
several control-plane nodes, an owner's attempt to use another client ID, and
everything that is not built: `--check`, `--own-provider`, the new rules of the
webhook and the operator's part in a move.
