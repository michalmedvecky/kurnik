# The web console for your tenants

Tenants' owners open a web address, sign in with your identity provider and see
their quota, clusters and alerts, without a kubeconfig and without installing
anything. The console can also show administrators every tenant.

It is off until you turn it on, because it changes who can reach the management
cluster: **its API server then accepts the tokens that your identity provider
issues for the console.** A person who signs in gets what kurnik grants them, and
no more: an owner their tenants, an administrator the role below, everybody else
nothing.

If only you need the console, on your own machine and with your own kubeconfig, use
[`kurnik console`](poc-quickstart.md#web-console) instead; it needs none of this.

## What you need

- An OpenID Connect provider whose certificate and address the management host can
  use, set with [`kurnik init --oidc-issuer-url`](poc-quickstart.md#install). Its
  administrator, not its users, must decide what the username and group claims say.
- Port 30444 of the management host, open to the people who will use the console.
  A management cluster made by an older kurnik does not publish it:
  [see below](#an-installation-from-before).

## 1. Register the console at the provider

Make a **new client** there, for the console only:

| Setting | Value |
| --- | --- |
| Client ID | `kurnik-console`, or a name of yours (`--console-client-id`) |
| Type | public, with PKCE (`S256`); no secret |
| Redirect address | `https://<address of the console>/oidc-callback`, for example `https://192.0.2.5:30444/oidc-callback` |
| Claims in the ID token | the same username and groups as for the clusters (`--oidc-username-claim`, `--oidc-groups-claim`) |
| Life of the ID token | at most what `--oidc-max-token-lifetime` says, 24 hours by default; an hour is a good choice |

Do not reuse the client ID of the clusters or of a tenant: kurnik refuses it here,
and refuses the clusters of a tenant that is given it later. A token for a cluster is good only in the tenant's own
clusters, and must not open the management cluster.

## 2. Install it

With a new installation, add the options to `kurnik init`. To an installation
you have, add the console alone:

```shell
kurnik console install --console-url https://192.0.2.5:30444 --console-admin-group platform-admins
```

| Option | Use |
| --- | --- |
| `--console-url https://HOST[:PORT]` | Required the first time: the address people open. It leads to port 30444 of this host, directly or through a proxy or a load balancer of yours that passes TLS on. |
| `--console-client-id ID` | The client from step 1 (default `kurnik-console`). |
| `--console-admin-group GROUP` | People in this group at the provider manage every tenant and cluster in the console. Without it, administrators use `kurnik console`. `none` takes the right away again. |
| `--console-cert-file`, `--console-key-file` | A certificate that your people's browsers know, for the address. Run the command again with the new files before it expires. `--console-cert-file none` goes back to the certificate that kurnik makes. |
| `--console-image` | An image you built from source; with `--load-images`, copied from Docker into kind. Give it on every run: without it, the console gets the image of this release. |

The command checks that the management cluster reaches the provider, installs the
console in the namespace `kurnik-console`, and at the end restarts the management
cluster's API server with the provider's settings. That takes about a minute, during
which `kubectl` gets no answer; tenants' clusters keep running. kurnik then waits
until the controllers' webhooks answer again. If it warns after four minutes that some
do not, the sign-in is set, but the cluster may refuse changes with `failed calling
webhook`: `kubectl get pods -A` shows which controller is not ready. If the API server
does not start, kurnik puts its old settings back and says why. If you interrupt the
command and the API server does not answer afterwards, `kurnik console uninstall`
repairs it.

`kurnik init` keeps the console from then on, also without the options, and brings
it to its own version when you upgrade.

**Without a certificate of yours** the console has one from an authority that kurnik
makes. Browsers warn about it until they know the authority:

```shell
kubectl -n kurnik-console get secret kurnik-console-ca -o jsonpath='{.data.ca\.crt}' | base64 -d > kurnik-console-ca.crt
```

**Check:** open the address and press **Sign In**. In a private window, sign in as
an owner: **kurnik** in the sidebar shows their tenant. Someone who owns none is
told so.

## What people can do

| Who | Rights |
| --- | --- |
| Owners of a tenant (`spec.owners` of the `Tenant`: `group:<name>` or `user:<name>`, as the provider names them) | The same as with a kubeconfig of theirs: their clusters, backups, retained volumes and alert receivers |
| Members of `--console-admin-group` | Every `Tenant`, its quota and owners: create, change, delete. In the tenants' namespaces, what owners can. Environments and machines: read. No Secrets of the management cluster, so no token of Proxmox |
| Everybody else at the provider | Nothing |

- **Give the administrators' group only to the platform's administrators.** Whoever may
  change `spec.owners` can make themselves an owner of any tenant, and an owner is
  `cluster-admin` in the tenant's clusters.
- **To take a right away**, change `spec.owners`, which works at once, or the
  person's groups at the provider, which works when their token ends.
- **When the token ends**, the console asks to sign in again.
- **Whoever can change the claims at the provider** can become an administrator
  here, or an owner of any tenant. Protect it as you protect Proxmox.
- The console keeps no right of its own. It acts with the token of the person who
  signed in, which stays in a cookie that scripts of the page cannot read.

## Remove it

```shell
kurnik console uninstall
```

The API server restarts and accepts no tokens of the provider any more. Sign-in to
the tenants' clusters stays.

## An installation from before

A management cluster that an older kurnik made may not publish port 30444, and kind
cannot add a port later; `kurnik console install` says so and changes nothing. Make
the management cluster again from a backup, with this version of kurnik. The
tenants' clusters keep running, while the volumes inside the management cluster are
lost: with the bundled object store also [the backups of the tenants'
clusters](backup.md):

1. Run `kurnik init` of this version with your usual options.
2. Take a [backup](backup.md) and check that it is where you expect it.
3. `kind delete cluster --name kurnik`
4. [Restore](backup.md#restoring), with `--hosted` if you had it.
5. Run `kurnik console install` as above.

## After a restore

`kurnik restore` brings the console back with the management cluster, and has the
new API server accept its sign-in again. If it warns that this failed, run `kurnik console install` without options.

## When something does not work

- **The provider says that the redirect address is unknown.** It must be exactly
  `<--console-url>/oidc-callback`, the port included.
- **After signing in, the console asks to sign in again.** The API server refuses
  the token; it does not tell the browser why, but logs it:

  ```shell
  kubectl -n kube-system logs kube-apiserver-kurnik-control-plane | grep -i 'authenticate the request' | tail -3
  ```

  Usually the token lives longer than `--oidc-max-token-lifetime`, or it lacks the
  username claim.
- **An owner sees no tenant.** The name in `spec.owners` is not the one in the
  token. For groups, the provider must put the groups into the ID token when
  asked for the scopes in `--oidc-scopes`.
- **The browser does not reach the address.** Check port 30444 in the firewall of the
  management host or of the appliance's VM.
