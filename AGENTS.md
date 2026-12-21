# AGENTS.md

Instructions for every AI agent working in this repository. Read this first.
Humans are welcome to read it too.

## What kurnik is

An open source platform that runs Kubernetes clusters on Proxmox VE
(Apache-2.0). The full design is the [specification](dev-docs/spec/spec.md).

- Built on Cluster API. A cluster is a plain `Cluster` object with a managed
  topology; kurnik adds no cluster API of its own.
- Reused, not rewritten: the Proxmox infrastructure provider (CAPMOX), the
  kubeadm providers, Kamaji for hosted control planes, the Proxmox CSI plugin
  and cloud controller, Cilium, the cluster autoscaler.
- New code: the tenant operator (`ProxmoxEnvironment`, `Tenant`, quota and
  policy webhooks, a network per tenant), the cluster classes and add-on set,
  the installer CLI `kurnik` with the offline bundle, and the end-to-end suite.
- API group `kurnik.run`. Go, kubebuilder, controller-runtime.

## Principles

1. **Reuse before writing.** If an upstream project does it, use it and
   contribute there. New code needs a reason written down.
2. **Cluster by apply.** One file, `kubectl apply`, a working cluster. The
   default path needs no options.
3. **Generic.** kurnik knows only a Proxmox API endpoint and credentials. No
   assumption about any particular installation, in code, tests or docs.
4. **Limits are enforced.** A tenant cannot see, reach or exhaust another.
   Every refusal says why and what to do.
5. **Proven on real systems.** No feature without an end-to-end test; claims
   about storage, HA and upgrades come from the hardware run, not from mocks.
6. **Deployable by agents and by people.** An AI agent installs it end to
   end; a person does it with only `docs/`.

## Language

Everything written in this repo is in English: code, comments, commits, PRs,
issues, docs. The product owner may write to you in Czech; answer in English.

## Repository layout

| Path | Contents |
| --- | --- |
| `docs/` | User documentation: install, configure, operate. |
| `dev-docs/` | Developer documentation, owned by the teams. |
| `dev-docs/spec/spec.md` | The design. Changing it needs the product owner. |
| `dev-docs/plan.md` | Phases, work packages per team, order of work. |
| `dev-docs/contracts/` | Interfaces between teams (APIs, class variables, formats). |
| `dev-docs/decisions/` | Short decision records, one file per decision. |
| `dev-docs/resources.md` | Infrastructure and resources, owned by team 5. |
| `PATCHES.md` | Patches carried against other projects, owned by team 3. |
| `.claude/agents/` | Agent definitions for team leads and roles. |
| `.claude/skills/` | Agent skills, such as `kurnik-install`: deploy kurnik from `docs/` alone. |

Code directories are added by the team that owns them, with a short
`README.md` each.

## Teams

Work is split between five teams of agents. Each team has a **lead** who owns
the quality of the team's output, assigns and collects work from the team's
roles, and coordinates with other leads.

| Team | Owns |
| --- | --- |
| 1 Clusters | Cluster classes, add-on set, node images, upgrades, autoscaling, hosted control planes |
| 2 Tenancy | Tenant operator, its APIs and webhooks; Proxmox pools, tokens, quota and tenant networks |
| 3 Providers and storage | Integration with and contributions to CAPMOX, the CSI plugin and the cloud controller; shared-LVM storage; HA and anti-affinity; carried patches |
| 4 Experience | Installer CLI `kurnik`, offline bundle, user docs; UX and naming across the product |
| 5 DevOps and test | CI, end-to-end suite, releases and signing, test infrastructure, deployment testing from docs only |

Roles used inside teams, as relevant: developer, UX designer, tech writer,
reviewer, and critic (pushes every output toward excellence). Lead and role
definitions live in `.claude/agents/`. A lead runs as its own session (for
example `claude --agent team1-clusters-lead`) and delegates to role subagents.

## How teams coordinate

Agents and teams talk to each other in GitHub issues and pull request
comments. Questions, handoffs, review requests, blockers and answers between
leads or roles are written there, so every exchange is visible, linkable and
outlives the session that wrote it. A conclusion reached anywhere else is
posted to the relevant issue before anyone acts on it.

- **Work items** are GitHub issues labelled `team:<n>`. A handoff to another
  team is an issue for that team, linking what it needs.
- **Contracts** between teams are files in `dev-docs/contracts/`. A change to
  a contract needs approval from the lead of every team that depends on it.
- **Decisions** that others must follow get a short record in
  `dev-docs/decisions/` (context, decision, consequences).
- **Resources** (a Proxmox test cluster, storage, addresses, accounts): ask
  team 5 with an issue; team 5 records what exists in `dev-docs/resources.md`
  and escalates to the product owner what it cannot provide. Nobody touches a
  test system that is not listed there.
- **Upstream.** A patch against another project is carried only after its
  upstream pull request is open, and is listed in `PATCHES.md`
  ([decision 0007](dev-docs/decisions/0007-upstream-first-patches.md)).
- The **product owner** sets priorities and decides scope. Anything that
  changes the product's goal, a public API, licensing, or what a tenant can
  reach goes to the product owner.

## Documentation

- Write docs as you work, not at the end.
- Developer docs go to `dev-docs/`, user docs to `docs/`.
- Before docs are handed to another team, someone other than the author
  reviews them (usually the team's tech writer or reviewer).
- Team 5 tests installation using only `docs/`. If they need to read code,
  the docs are wrong.

## Pull requests

- Small and focused: one concern per PR, readable in about ten minutes.
- Describe what changed, why, and how it was tested.
- Every PR is reviewed by someone other than its author; the owning team's
  lead approves the merge.
- Never skip, disable or weaken a test to get green.
- No secrets in the repo, ever. No name, address or credential of a real
  Proxmox installation either; examples use documentation ranges.
