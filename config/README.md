# config

Kustomize manifests that deploy the tenant operator, generated and kept in
step by kubebuilder and `make manifests`. Owned by team 2.

`monitoring/` is not part of the operator's tree: it is managed monitoring
(decision 0031, contract `dev-docs/contracts/monitoring.md`), which
`kurnik init` applies on its own, with `monitoring/object-store/` for the
bundled object store.

`console/` is not either: it is the web console in the management cluster
(decision 0048), which `kurnik console install` and `kurnik init --console-url`
apply. Owned by team 4.
