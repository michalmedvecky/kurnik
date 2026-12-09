# Contributing to kurnik

kurnik is built by people and AI agents together, under the same rules. Read
[AGENTS.md](AGENTS.md) for the principles, the teams and how work is
coordinated, and the [specification](dev-docs/spec/spec.md) for what is being
built.

## Build and check

There is no code yet. The work package that adds the first code also adds
`scripts/check`, which runs exactly what CI runs, and describes it here.

## Pull requests

Follow [AGENTS.md, Pull requests](AGENTS.md#pull-requests). In addition:

- State which exit criteria of the [plan](dev-docs/plan.md) the change meets
  and how you verified it. Claims about storage, HA or upgrades name the
  system they were measured on.
- A patch against another project follows
  [decision 0007](dev-docs/decisions/0007-upstream-first-patches.md).

Contributions are licensed under the [Apache License 2.0](LICENSE).

## Security issues

Do not open a public issue. See [SECURITY.md](SECURITY.md).
