# Contributing to kurnik

kurnik is built by people and AI agents together, under the same rules. Read
[AGENTS.md](AGENTS.md) for the principles, the teams and how work is
coordinated, and the [specification](dev-docs/spec/spec.md) for what is being
built.

## Build and check

You need Go (the version in `go.mod`; older Go toolchains download it by
themselves), `make` and `git`. Every other tool is fetched on first use at a
pinned version (`Makefile`, `.custom-gcl.yml`, `scripts/check`).

```bash
scripts/check     # everything CI runs; run it before every push
make help         # single steps: build, test, lint, lint-fix, manifests, ...
```

`scripts/check` verifies, in this order: `go.mod` is tidy, every Go file has
the licence header, generated files are up to date, lint, tests, build, that
no step rewrote a file, and known vulnerabilities (`govulncheck`, needs access to `vuln.go.dev`). CI runs
the same script and nothing else, plus a smoke test that deploys the operator
to a kind cluster (`make test-e2e`, needs Docker and kind). `make
docker-build` needs a `golang` base image at least as new as the Go version
in `go.mod`; pull it again if the build says the version is too old.

The layout is the one kubebuilder generates (`PROJECT` records it): `cmd/` the
operator binary, `config/` its manifests, `test/` the kind smoke test, `hack/`
the licence header. New APIs are added with `kubebuilder create api`, after
their contract in `dev-docs/contracts/` is agreed.

## Pull requests

Follow [AGENTS.md, Pull requests](AGENTS.md#pull-requests). In addition:

- State which exit criteria of the [plan](dev-docs/plan.md) the change meets
  and how you verified it. Claims about storage, HA or upgrades name the
  system they were measured on.
- A patch against another project follows
  [decision 0007](dev-docs/decisions/0007-upstream-first-patches.md).

Contributions are licensed under the [Apache License 2.0](LICENSE).

## Code of conduct

Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md). Report a
problem to <conduct@kurnik.run>.

## Security issues

Do not open a public issue. See [SECURITY.md](SECURITY.md).
