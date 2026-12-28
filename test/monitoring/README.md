# test/monitoring

End-to-end check of managed monitoring as `kurnik` installs it
(decision 0031, contract `dev-docs/contracts/monitoring.md`), on kind, in CI
(`.github/workflows/monitoring.yml`): `kurnik monitoring` installs the
bundled SeaweedFS, Mimir and the monitoring gateway; credentials and limits
are written as the operator writes them; the isolation checks of the spike
(`test/monitoring-spike/check.sh`, bearer mode) run against kurnik's
gateway; a revoked token is refused; test alerts
reach a webhook, Slack's format and a mail server, but no blocked address
(`alert-sink.yaml`, `smtp-sink.sh`, `alerts_test.go`); network policies keep Mimir and the
object store closed to other namespaces.

What it does not cover: the operator issuing credentials for real clusters,
the collector in a workload cluster and tenant networks on Proxmox. Those
are the lab suite's (issue #80).
