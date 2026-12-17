# test

`e2e/` is the smoke test that deploys the operator to a kind cluster
(`make test-e2e`). It is not the end-to-end suite of the plan (work package
W2), which runs against a real Proxmox. Owned by team 5.

`lab/` is the PoC of that suite: `go test -tags=lab ./test/lab/` creates a
tenant, checks that an over-quota cluster is refused, creates a cluster,
serves a page from a volume behind a `LoadBalancer`, deletes the cluster and
the tenant, and checks on Proxmox that nothing is left. It needs a
management cluster made by `kurnik init`; the environment variables are in
`lab/lab_test.go`.

`nested/` runs `lab/` in CI against a Proxmox VE that runs in a virtual
machine on the runner; see its README.
