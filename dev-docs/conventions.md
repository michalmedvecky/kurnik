# Naming and UX conventions

Status: **draft** (work package W20, owned by team 4, binding for all teams
once the leads accept it). These conventions win over a contract. A contract
departs from them only through an exception listed in section 9, with its
reason. Section 10 lists where today's contract drafts do not follow them
yet.

The aim is that a person who learned one part of kurnik can guess the rest:
the same thing has the same name in the API, the CLI, the messages, the
metrics and the docs.

## 1. Words

Use these words, with these meanings, everywhere. Do not use the words in the
right-hand column.

| Word | Meaning | Not |
| --- | --- | --- |
| management cluster | The Kubernetes cluster that runs Cluster API and kurnik | admin cluster, mothership, hub |
| workload cluster | A cluster kurnik creates for a tenant. Plain "cluster" when no confusion is possible | guest cluster, child cluster |
| installation | One management cluster and everything it manages. Has an installation ID | instance, deployment |
| environment | One Proxmox VE cluster as kurnik sees it (`ProxmoxEnvironment`) | site, datacentre, region (see below) |
| tenant | A team with a quota, a network and a namespace (`Tenant`) | project, customer, organisation |
| tenant owner | A person or group listed in `Tenant.spec.owners` | tenant admin |
| platform administrator | Whoever operates the installation and writes `ProxmoxEnvironment` and `Tenant` | operator (see below), admin |
| Proxmox administrator | Whoever administers the Proxmox cluster. May be the same person | |
| system tenant | The tenant `system`, which will own the management cluster once that runs on Proxmox (after 0.1) | |
| release | A version of kurnik as a whole, for example `v0.1.0` | |
| installation ID | Five characters that mark what an installation owns on Proxmox | |
| storage ID | The name of a storage in Proxmox | datastore (that word is for the database of a hosted control plane) |
| VMID | The number of a VM on Proxmox. Upper case in prose | VM ID, vmid |
| tenant operator | The kurnik controller. Always with "tenant" in prose, because "operator" alone also reads as a person | kurnik controller, manager |
| class | A `ClusterClass` shipped by kurnik: `standard`, `hosted`, and after 0.1 `standard-ha` | flavour, template, profile |
| class release | A class under its full name, for example `standard-v0.1.0` | class version |
| node pool | A machine deployment in a cluster's topology | worker group, node group |
| node | A Kubernetes node | |
| Proxmox node | A physical host in a Proxmox cluster. Never plain "node" | host, hypervisor, PVE node |
| region, zone | Only as Kubernetes topology labels: region = one Proxmox cluster, zone = one Proxmox node. Not used as product concepts | |
| hosted control plane | A control plane that runs as pods in the management cluster (class `hosted`) | virtual control plane, HCP |
| add-on set | The charts kurnik installs into every cluster of a class release | addons, bundle (see below) |
| bundle | The offline archive made by `kurnik bundle`. Nothing else | |
| node image | The VM template a node is cloned from | OS image, golden image |
| platform values | What the tenant operator writes into a cluster for its class (variable `kurnik`) | system variables |
| volume guard | The CSI proxy that enforces disk quota and volume ownership | CSI proxy, gatekeeper |
| quota | The limits in `Tenant.spec.quota` | limits, budget |
| reserved, used | Reserved = granted worst case. Used = measured on Proxmox | allocated, consumed |
| worst case | What a cluster needs with every node pool at its maximum and one extra node per pool and per control plane during an upgrade | |
| retained volume | A volume that outlived its cluster or its claim | orphan |
| grant | The tenant operator's decision that a cluster or a volume fits the quota. "Admission" only for Kubernetes admission webhooks | approval |
| refuse | What kurnik does to a request that breaks a rule. A refusal always has a message (section 7) | deny, reject, block |

Product names are written as their projects write them: Proxmox VE (then
"Proxmox"), Cluster API, Kubernetes, Cilium, Kamaji, Flatcar, Ubuntu. The
product is **kurnik**, always lower case; reword a sentence that would start
with it. Code font only when it means the command.

## 2. The API

- Group `kurnik.run`. Kinds are singular nouns in PascalCase
  (`ProxmoxEnvironment`, `Tenant`; `Volume` is planned, #235). kurnik adds no kind for
  something Cluster API already has.
- Fields are camelCase. An acronym keeps one case, as in Kubernetes: lower
  at the start of a name, upper inside it (`vmidRange`, `dnsServers`,
  `machineVMIDs`, `memoryGiB`).
- **Units are in the name** when a field is a number: `memoryGiB`, `diskGiB`,
  `sizeGiB`, `tokenMaxAgeDays`. Sizes are whole GiB (2^30 bytes); never MB,
  GB or a Kubernetes quantity string in kurnik's own fields. CPU is counted
  in `vcpus`. Durations are whole numbers with the unit in the name
  (`...Seconds`, `...Days`), as in Kubernetes and Cluster API; no duration
  strings.
- A moment in time is an RFC 3339 timestamp in a field that ends in `Time`
  (`creationTime`, `lastAttemptTime`).
- A reference to another object by name alone is `<kind>Name`
  (`environmentName`, `clusterName`); a structured reference ends in `Ref`
  (`credentialsRef`). A list is a plural noun.
- In `spec`, a switch is an enumeration with named values, not a boolean,
  unless there can never be a third state. Observed facts in `status` may be
  booleans.
- Network fields are lists from the first version (subnets, addresses, DNS
  servers), so that IPv6 and dual stack do not change the shape of the API.
- Names of `ProxmoxEnvironment` and `Tenant`: lower-case letters, digits and
  `-`, starting with a letter, at most 32 characters.
- Defaults are chosen so that the shortest valid object is the recommended
  one. A field without a safe default is required, and the refusal says what
  to write.
- **Conditions** are `metav1.Condition`, used as Cluster API uses them.
  Every kind has the summary condition `Ready`. Types are PascalCase and
  state the good case (`NetworkReady`, `WithinQuota`, `Granted`), so `True`
  always means healthy. This is on purpose stricter than Cluster API, which
  also has types such as `Deleting`. Reasons are PascalCase and stable; they
  are API and may be matched by tools. Messages follow section 7 and may
  change.
- Components act on conditions (with `observedGeneration` equal to the
  object's generation). A `phase` field, where a kind has one, is a summary
  for people and nothing acts on it.
- kurnik writes conditions only on its own kinds. What it has to say about
  a `Cluster` goes into an event on the `Cluster` and into
  `Tenant.status.clusters`.
- **Events** use the same reasons as conditions.
- A field, a condition type or a reason is never renamed inside an API
  version.

## 3. Names in Kubernetes

| Thing | Name |
| --- | --- |
| Namespace of kurnik itself | `kurnik-system` |
| Namespace of a tenant | `tenant-<tenant>` |
| Labels and annotations | prefix `kurnik.run/`, key in kebab-case: `kurnik.run/tenant`, `kurnik.run/allow-delete-with-retained-volumes` (not built yet, #235), `kurnik.run/allow-part-delete` |
| Finalizers | `kurnik.run/<what-is-cleaned-up>` |
| RBAC objects | `kurnik:<role>[:<object>]`, for example `kurnik:tenant-owner`, `kurnik:kubeconfig:<cluster>` |
| Secrets with a Proxmox token | `proxmox-<component>`: `proxmox-capmox`, `proxmox-csi`, `proxmox-ccm` |
| Other objects kurnik creates in a tenant namespace | start with `kurnik-`, or are named after their cluster as Cluster API does (`<cluster>-kubeconfig`) |
| `Volume` objects (not built yet, #235) | the name of the disk on Proxmox, `vm-<controllerVMID>-pvc-<uid>` |
| Classes | `<class>-v<release>`, see decisions [0018](decisions/0018-class-names-carry-the-release.md) and 0033 |
| Field manager for server-side apply | `kurnik-<component>` |

A user's `Cluster` may not have a name that starts with `kurnik-` or
`proxmox-`, and is at most 32 characters, like a tenant's: names of VMs,
RBAC objects and tags are derived from it. A node pool name is at most 16
characters. The prefix `kurnik.run/` on labels and annotations is the
platform's: users may set only the keys a contract names.

## 4. Names on Proxmox

- What the tenant operator creates on Proxmox itself (pools, users, roles,
  ACLs) is named `kurnik-<installation ID>-...` and repeats the ID in its
  comment: pool `kurnik-<id>/<tenant>`, and per token a user
  `kurnik-<id>-<tenant>_<token>@pve` holding that one token
  ([0030](decisions/0030-delegated-platform-role.md), point 6; a tenant
  made before keeps pool `kurnik-<id>-<tenant>` and one user
  `kurnik-<id>-<tenant>@pve` with all its tokens). Tokens are named after
  the component that uses them (`capmox`, `csi`, `ccm`). A replacement
  token (rotation by age, or a lost Secret) takes the next number: `capmox-2`, `capmox-3`, and so on, never a
  number used before by a token that still exists. `capmox` is token 1;
  there is no `capmox-1`. A token of the tenant's user whose name is none
  of these is not kurnik's and is left alone.
- Where Proxmox limits a name too tightly for this (a vnet name has at most
  8 characters), the tenant operator generates the name, records it in the
  object's status and writes the installation ID into the comment.
- Firewall objects (decisions 0023 and 0030, point 4) live on each tenant
  VM: VM ipsets `kurnik-<id>-own` (the tenant's subnets),
  `kurnik-<id>-tenants` (every tenant subnet of the installation) and
  `kurnik-<id>-proxmox` (every address of the Proxmox hosts), and VM rules
  that name them as `+guest/<ipset>`. The VM ipset `ipfilter-net0` holds
  the tenant subnet (decision 0026). A cluster with native routing has no
  `ipfilter-net0`: Proxmox filters on it whenever it exists. Tenants made
  before 0030, point 4 also have datacenter ipsets `kurnik-<id>-_tenants`
  and `kurnik-<id>-<tenant>` and a security group `kurnik-<id>-<hash>`;
  kurnik no longer writes them and removes them with the tenant.
- What other components create (VMs and their disks by CAPMOX, volumes by
  the CSI plugin, bootstrap images) cannot carry the ID in its name. It
  belongs to the installation because it sits in a pool or a VMID range that
  does.
- kurnik never changes, adopts or deletes a Proxmox object that is neither
  marked with its own installation ID nor inside such a pool or VMID range.
- Node image templates and their pool are shared by the installations on
  one Proxmox cluster and are not marked with an ID; `kurnik image` never
  deletes a template it did not upload in the same run.
- Role names are set in the contract "Proxmox privileges per component".
  Whether all these names fit Proxmox's limits is confirmed in spike S3.
- VM names are the machine names Cluster API generates; kurnik does not
  rename them. VMs carry the tags `kurnik`, `kurnik-<id>` and the tenant and
  cluster names, for people who look at the Proxmox UI (section 11).
- Docs, tests and examples never contain the name, address or credential of
  a real installation. Use `pve1`, `pve2`, `pve3` for Proxmox nodes,
  `example.com` for names, `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`
  and `2001:db8::/32` for addresses, `team-a` and `team-b` for tenants,
  `main` for an environment. An example that needs more networks splits
  these ranges. Pod and service ranges inside a cluster are private by
  nature and use `10.244.0.0/16` and `10.96.0.0/12`.

### Images

Every container image kurnik installs is `repository:tag@sha256:digest`, with
the digest of the index for all platforms, because a tag can be moved to
another image (`TestImagesArePinned`, `TestControllerImagesArePinned`). By tag
alone are only cert-manager's, which clusterctl picks, those Kamaji picks for
hosted control planes (Kubernetes, Konnectivity), and those of class releases
up to standard-v0.6.0 and hosted-v0.2.0, which are frozen; images that only
tests use may be. A new version changes tag and digest. For `registry.k8s.io`
the digest is in the promotion manifests of
[kubernetes/k8s.io](https://github.com/kubernetes/k8s.io/tree/main/registry.k8s.io/images),
elsewhere `docker buildx imagetools inspect <image>` prints it. Base images in
the Dockerfiles get no fixes by themselves: take their new digests for every
release.

## 5. Metrics and logs

- Metrics start with `kurnik_`, then the subject, then what is measured, in
  snake_case and Prometheus base units, with the unit as a suffix:
  `kurnik_tenant_token_age_seconds`. Bytes and seconds, not GiB and hours.
  Counters, and only counters, end in `_total`.
- A metric that covers several resources under a label `resource` (as
  `kube_resourcequota` does) has no unit suffix; the label value carries it:
  `kurnik_tenant_quota_used{resource="memory_bytes"}`.
- What a metric is about is named with the words of section 1 in snake_case
  (`tenant`, `class`, `component`). The workload cluster is
  `workload_cluster`, not `cluster`: monitoring backends use `cluster` and
  `namespace` for where a metric came from. Other labels (`resource`,
  `phase`, `call`, `result`) are listed with their values where the metric
  is defined.
- No label whose values grow without bound: no volume names, no machine
  names. `workload_cluster` is accepted; a tenant has at most
  `quota.clusters` of them at a time.
- Logs are structured (key and value), written through `logr`. Keys are the
  same camelCase names as API fields. A message starts with a capital letter,
  has no full stop and no values inside the text; values go into keys.
- A secret, a token or a kubeconfig is never logged, at any level.

## 6. The command line

The CLI is `kurnik`. It installs and maintains an installation; it is not a
second way to manage clusters, which is `kubectl apply`.

- Commands are single verbs or nouns in lower case: `kurnik init`, `bundle`,
  `load`, `image`. A subcommand is added only when it is a different job
  (`kurnik image build`, `kurnik image upload`).
- Flags are long, kebab-case and spelled as the API field they fill:
  `--bootstrap-storage`, `--vmid-range`. Short flags only for `-h`, `-o`
  and `-f`. A switch is `--thing`, never `--no-thing=false`.
- Everything can be given without a terminal: every question a command would
  ask has a flag, a key in the file given by `-f`, and an environment
  variable `KURNIK_<FLAG_IN_UPPER_SNAKE_CASE>`. Order of precedence: flag,
  environment, file, default. With no terminal attached a command never
  waits for input; it fails and names the missing value.
- Secrets are never taken from a flag value. A secret has a flag that names
  a file (`--token-file`, `-` for standard input) and an environment
  variable for the value itself (`KURNIK_TOKEN`).
- Results go to standard output, progress and logs to standard error.
  `-o json` gives a stable, documented result for agents and scripts; the
  default is text for people. Colour and progress animation only on a
  terminal, and never with `NO_COLOR` set.
- Exit codes: `0` done; `1` failed; `2` wrong usage (unknown flag, missing
  value); `3` a prerequisite on Proxmox or in the cluster is not met, nothing
  was changed.
- A command that changes something says what it will change before it does,
  and can be run again after a failure: it continues or reports that nothing
  is left to do. A step that destroys something needs `--yes` when there is
  no terminal.
- `--dry-run` exists on every command that changes Proxmox or a cluster. It
  runs every check, changes nothing and prints what would be created,
  changed or deleted.
- The kubeconfig is found as `kubectl` finds it (`--kubeconfig`,
  `KUBECONFIG`, the default path), and `--context` works.
- `kurnik version` prints the release, and with `-o json` also the versions
  of the components that release pins.

## 7. Messages

Every refusal, failed check and not-Ready condition answers three questions,
in this order, briefly: one sentence per broken rule, then one that says
what to do.

1. **What** was refused or is wrong, naming the object and field.
2. **Why**, with the numbers or names that decided it.
3. **What to do**, as an action the reader can take, and who can take it
   when it is not the reader.

```text
Cluster "shop" needs 80 GiB of memory at its largest (3 control-plane nodes
and up to 5 workers of 8 GiB each, with one extra of each during an upgrade),
but tenant "team-a" has 32 GiB left of 256 GiB. Lower the maximum of node
pool "default" or ask a platform administrator to raise the tenant's quota.
```

- Write for the person who made the request, in the words of section 1 and
  with the field names they wrote, not with names from inside kurnik or an
  upstream project.
- Say what is true, not what might be: no "may", "possibly", "an error
  occurred". When kurnik passes on an upstream error, it says first what it
  was doing and quotes the upstream text after.
- No blame and no "please", "sorry", "oops", exclamation marks or capitals
  for emphasis.
- One refusal lists every rule the request breaks, not only the first.
- A message never contains a secret. A message a tenant owner can read
  never contains a fact about another tenant (not its name, not its usage,
  not the free space of a shared storage). Messages on
  `ProxmoxEnvironment` are for platform administrators and may name tenants.
  Messages on a `Tenant` are read by its owners too (console contract, C4)
  and name no other tenant.
- The same condition gives the same message in the webhook, the condition
  and the CLI. Message texts live in one place per component, so a tech
  writer can review them.

## 8. Writing

- English, British spelling in prose (`licence` the noun, `behaviour`,
  `colour`), matching what the repository already uses. Identifiers follow
  the spelling of Kubernetes and of the tools around it, which is American
  (`finalizers`, `--color`, `NO_COLOR`).
- Short sentences, present tense, active voice, second person in user docs
  ("you apply the file"). Sentence case in headings.
- Dates are `YYYY-MM-DD`. Versions are written with `v` where they are a tag
  or a Kubernetes version (`v0.1.0`, `v1.36.2`) and without when they are a
  line ("Kubernetes 1.36", "kurnik 0.1").
- Code font for everything a reader could type or will see printed: commands,
  field names, object names, values. Kinds are in code font when the object
  is meant (`Tenant`) and plain when the idea is meant (a tenant).
- An example is complete enough to apply, uses the default path first and
  only the names and ranges of section 4.
- User docs (`docs/`) do not send the reader to `dev-docs/` or to code.

## 9. Exceptions

A contract may depart from these conventions only when it is listed here.

| Where | Departure | Reason |
| --- | --- | --- |
| Address pools in a tenant namespace | named `nodes` and `load-balancers`, without `kurnik-` | short names that users see in address claims; no user-written object is of that kind, so nothing can collide |
| `Volume` (not built yet, #235) | has a `phase` next to its conditions | owners read it in `kubectl get`; nothing acts on it |

## 10. Applied to the drafts

When these conventions were written, the contract drafts and the
specification's examples were brought in line (2026-12-10):
`controllerVMID`, `tokenMaxAgeDays`, `creationTime`, `environmentName`, the
token field and metric label `component`, the metric label
`workload_cluster`, `kurnik_tenant_addresses_capacity` in place of a gauge
that ended in `_total`, "platform administrator" for the person, "grant" for
volumes, and the example environment `main`.

## 11. Open points

- **CLI output format.** `-o json` is proposed as the only machine format;
  whether `yaml` is also needed is left to the first user of `kurnik init`
  in CI (team 5).
- **Exit code 3** for unmet prerequisites is a proposal; team 5 confirms it
  is useful in the installation test.
- **VM tags on Proxmox** (section 4) depend on what CAPMOX lets a class set;
  team 3 confirms in spike S3a or the tags are dropped.
- **A check in CI** for the words of section 1 (a word list for the docs
  linter) is proposed for W16.
- **Name lengths.** The limits of section 3 are a first estimate; spike S3
  measures what Proxmox accepts.
