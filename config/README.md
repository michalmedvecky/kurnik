# config

Kustomize manifests that deploy the tenant operator, generated and kept in
step by kubebuilder and `make manifests`. Owned by team 2.

`monitoring/` is not part of the operator's tree: it is managed monitoring
(decision 0031, contract `dev-docs/contracts/monitoring.md`), which
`kurnik init` applies on its own, with `monitoring/object-store/` for the
bundled object store.
