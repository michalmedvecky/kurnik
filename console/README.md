# console

The kurnik web console: a [Headlamp](https://headlamp.dev) plugin for tenant
owners and platform administrators. Owner: team 4.
[Decision 0024](../dev-docs/decisions/0024-console-built-alongside-0.1.md)
chose Headlamp; the [console contract](../dev-docs/contracts/console-api.md)
says what the console reads and writes. It ships in 0.2.

The console is a client of the management cluster's API and nothing else.
It calls the API with the user's own token and has no privilege the user
lacks with `kubectl`. It never decides a rule the platform enforces (quota,
classes, versions): it asks the API server with a dry run.

## Who sees what

The plugin asks the API server about the user's own permissions
([src/lib/whoami.ts](src/lib/whoami.ts)):

- A `SelfSubjectAccessReview` for listing `tenants`: allowed means a
  **platform administrator**.
- A `SelfSubjectRulesReview`: rules that name tenants make the user the
  **owner** of those tenants. The operator binds owners to the ClusterRole
  `kurnik:tenant-reader:<tenant>` (contract C4), and a rules review returns
  the rules of ClusterRoleBindings, so the owned tenants' names are in it.
  The plugin reads each with `fieldSelector=metadata.name=<tenant>`.
- Neither: the plugin says the account owns no tenant, or, when the API
  server marks its answer incomplete, that it cannot tell.

This only chooses screens. Every read uses the user's own token, so the
console never shows what the user could not read with `kubectl`.

## Screens

| Route | Who | What |
| --- | --- | --- |
| `/` (cluster overview) | everyone | tenant owners are sent to `/kurnik`, so the management cluster opens on their tenant (Headlamp's overview lists nodes and events they cannot read); everyone else, and any view of several clusters, gets Headlamp's own overview. Headlamp's **Cluster** sidebar item therefore also leads owners to the console. |
| `/kurnik` | everyone | owners: their tenant's quota and clusters; administrators: tenants, Proxmox environments, all clusters |
| `/kurnik/tenants/:tenant` | owners of it, administrators | one tenant's quota, the alerts that fire (from managed monitoring, read again every 30 seconds), where alerts are sent (add one, dry run first; **Send a test**; **Delete**), clusters, what their backups take, and the volumes that outlived their cluster: **Give to a cluster** and **Take back** (dry run first), **Delete** (confirmed by typing the name) |
| `/kurnik/tenants/:tenant/new-cluster` | owners, administrators | the create-cluster form with the platform's dry-run answer |
| `/kurnik/clusters/:namespace/:name` | owners, administrators | one cluster: state, its alerts, its load over the last day (processors, memory, the fullest volumes), node pools, nodes, backups of its etcd, access and kubeconfig, conditions, events; **Upgrade Kubernetes** (dry run first) with how many nodes are done; **Change the schedule** of the backups; **Move to a newer class** (dry run first, can be cancelled while it is prepared) with the move's progress; **Restore** from a backup (the platform says what would be lost, confirmed by typing the name) with its progress; **Delete cluster** (dry run first, confirmed by typing the name; when volumes marked to be kept would go too, the owner has to agree to that) and, while Cluster API removes it, the deletion's progress (nodes left, the `Deleting` condition). The page watches the cluster, so it says when the deletion has finished. |

Administrators change a tenant's quota from the tenants table. Every
write is sent as a dry run first, and the console shows what the API
server answers.

## Layout

| Path | Contents |
| --- | --- |
| `src/index.tsx` | Registers the sidebar entry and routes. |
| `src/components/` | Screens. |
| `src/lib/` | Logic with no Headlamp dependency, unit tested: reasons of platform messages, quota display, cluster state, offered classes, who the viewer is. |
| `src/resources/` | Types of the contract's objects and their Headlamp classes. |
| `locales/<lang>/translation.json` | Message catalogues. English is the source. |
| `fixtures/` | Objects with filled statuses for development and CI (contract, section 7). |
| `scripts/` | Checks CI runs. |

## Develop

Node 22. Built with `@kinvolk/headlamp-plugin` 0.14 and tested with Headlamp
0.46; older Headlamp releases are not supported. In this directory:

```sh
npm ci
npm run lint && npm run tsc && npm test && npm run build
```

### Against fixtures

Any cluster without kurnik will do, for example kind:

```sh
kind create cluster --name console
node fixtures/load.mjs --crds     # CRDs of kurnik and Cluster API, classes, fixtures
scripts/check-owner-view          # what the console relies on to find an owner's tenant
```

`--crds` installs the CRDs of this repository and of Cluster API (the
version is pinned in `fixtures/load.mjs`). Without it, only the objects are
applied. The fixtures hold:

| Object | What it shows |
| --- | --- |
| `ProxmoxEnvironment` `main` | three nodes, one offline, with capacity (C3) |
| `Tenant` `team-a` | near its quota; owners: group `team-a-owners` |
| `Cluster` `web` | granted and available, with backups |
| `Cluster` `shop` | granted, autoscaled pool growing, one worker still provisioning; its last backup did not fit in the quota |
| `Cluster` `batch` | waiting for quota, with the refusal and its event |
| `RetainedVolume`s of `team-a` | one free, one waiting for a cluster, one in `web` |
| `AlertReceiver`s of `team-a` | one tested, one whose address is not allowed, one whose test waits for its turn |
| `Tenant` `team-b` | empty |
| `Tenant` `team-c`, `Cluster` `api` | the newest classes: hosted control plane, Flatcar nodes, a pool that scales from 0 |
| `Cluster` `moving` in `team-c` | on its way to a newer class release, can still be cancelled |
| `Cluster` `restoring` in `team-c` | being restored from a backup, too late to cancel |

`fixtures/rbac.yaml` copies (by hand, so keep it in step) what the operator grants the owners of team-a,
so the owner's view can be tried with impersonation
(`kubectl --as=alice --as-group=team-a-owners`) or a kubeconfig whose user
is in group `team-a-owners`.

### In Headlamp

Run Headlamp (the desktop app, or `headlamp-server` from its release) with
a kubeconfig for that cluster, then:

```sh
npm start     # builds on every change into Headlamp's plugin directory
```

The plugin appears as **kurnik** in the sidebar of each cluster.

## Localisation

Every string the console shows goes through `t()` from
`@kinvolk/headlamp-plugin/lib` and is written in English. After adding
strings:

```sh
npm run i18n          # updates locales/*/translation.json
```

then translate the new keys in every other catalogue. CI fails when the
catalogue misses a string of the code or a translation is empty. Czech
(`cs`) is the second catalogue; a new language is `npm run i18n <code>`
plus its entry under `headlamp.i18n` in `package.json`.

Platform messages (admission warnings and refusals, conditions, events) are
English and start with a stable reason, like `[OverQuota]`. The console
shows a translation by reason where it has one and the English text
otherwise (contract, section 6).

## Deploy

`kurnik console` ([cmd/kurnik/console.go](../cmd/kurnik/console.go)) runs
the image built from [Dockerfile](Dockerfile), Headlamp with this plugin
in `/headlamp/plugins/kurnik`, on the user's machine with a copy of the
contexts they choose from their kubeconfig, listening on 127.0.0.1 only and
below a random path (Headlamp's base URL), which is what keeps the machine's
other users out.
The [quick start](../docs/poc-quickstart.md#web-console) says how to use
it; CI runs it against the fixtures with an admin and an owner context
(`scripts/check-console-command`). The image pins the Headlamp release the
plugin is tested with; change both together.

`kurnik console install` ([cmd/kurnik/console_install.go](../cmd/kurnik/console_install.go))
runs the same image in the management cluster, from
[config/console](../config/console), where Headlamp signs people in at the
installation's identity provider as a public client with PKCE
([decision 0048](../dev-docs/decisions/0048-console-sign-in.md),
[user docs](../docs/console.md)). CI tries it on kind with a real provider and a
browser (`scripts/check-console-install`, `scripts/sign-in.mjs`), and the
nested Proxmox suite with the operator and after a restore.
