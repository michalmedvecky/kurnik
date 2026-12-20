# Sizing managed monitoring

Managed monitoring costs memory, CPU and disk on the management cluster,
and a little of each in every tenant cluster. Almost all of it follows one
number: the **active series** all tenants keep together. This page says how
to estimate it and what to give the management cluster for it. The figures
come from the lab (Proxmox VE 9, a kind management cluster, clusters of
class `standard-v0.2.0`) and from a load test with synthetic series; they
are a starting point, not a guarantee.

## 1. Estimate the series

Each tenant cluster sends about **8,000 active series per node**, one
sample per series every 60 seconds (a cluster of three nodes sent 24,900
series, 414 samples per second). Workloads with many pods, containers or
Services per node send more: kube-state-metrics and cAdvisor series grow
with objects, not with nodes.

| Tenant clusters | Nodes in all | Active series (about) |
| --- | --- | --- |
| 3 | 10 | 80,000 |
| 10 | 40 | 320,000 |
| 25 | 120 | 960,000 |

A tenant's metrics quota (`spec.quota.metrics.activeSeries`, 100,000 by
default) caps what its clusters send together: 100,000 series are about a
dozen nodes. Raise it for larger tenants. The sum of all tenants' quotas is
the most Mimir may have to hold, so size Mimir for that sum (section 2).
Each tenant is held to its own quota, but if the quotas add up to more than
Mimir is sized for, tenants inside their quotas can together take Mimir
past its memory; it then restarts, and every tenant's metrics pause until
it has replayed its log. See the sum with:

```shell
kubectl get tenants -o jsonpath='{range .items[*]}{.spec.quota.metrics.activeSeries}{"\n"}{end}' | paste -sd+ | bc
```

## 2. Size Mimir

Tell `kurnik init` (or `kurnik monitoring`) how many active series to size
for:

```shell
kurnik init ... --monitoring-series 400000
```

The default is 200,000. Running `kurnik init` again without the option
keeps the number set before. kurnik sets Mimir's memory and CPU from it,
and warns when the tenants' quotas add up to more. Changing it restarts
Mimir: tenants' metrics pause for the minute or two it takes to replay its
log, and the collectors send what they held back.

| `--monitoring-series` | Memory request | Memory limit | CPU request |
| --- | --- | --- | --- |
| 100,000 | 1,000 MiB | 2 GiB | 150m |
| 200,000 (default) | 1.7 GiB | 3.5 GiB | 200m |
| 400,000 | 3 GiB | 6.25 GiB | 300m |
| 1,000,000 (extrapolated) | 7.1 GiB | 14.5 GiB | 600m |

Measured: Mimir used 286 MiB with no load, 510 MiB with 50,000 series,
750 MiB with 100,000 and 1.4 GiB with 200,000 (working set, lab). The
request is 300 MiB and 7 MiB per thousand series, a little above the
steepest measured growth; the limit is twice the request, rounded up to
256 MiB, for the block Mimir cuts from its memory every two hours
(PEAK_PLACEHOLDER) and for queries. Mimir counts the series it holds in
memory, which under churn (pods replaced, series that stop) stays above
the active series for up to three hours. CPU stayed low: about 50 millicores at
200,000 series, with short peaks when the minute's samples arrive.

Mimir's volume (`mimir-data`, 10 GiB) holds its write-ahead log and the
last hours of data before they go to the object store:
DISK_PLACEHOLDER

The management cluster needs room for this next to everything else it
runs: with the default, give its nodes at least 4 GiB of memory beyond
what Cluster API, the providers and the operator take. Mimir stays
`Pending` when no node has its memory request free.

## 3. Size the object store

OBJECT_PLACEHOLDER

## 4. In each tenant cluster

The collector of every tenant cluster takes, measured on a cluster of
three nodes: the Prometheus agent 108 MiB, kube-state-metrics 14 MiB, and
node-exporter 8 MiB on each node. The agent grows with the cluster's
series, about 4 KiB per series.

The gateway, which every tenant cluster writes through, stayed under
30 MiB and a few millicores in every test.

## 5. Watch it

How many series Mimir holds, of all tenants, and per tenant:

```shell
kubectl -n kurnik-system run mimir-series --rm -i --restart=Never --image=curlimages/curl:8.11.1 -- \
  -s http://mimir.kurnik-monitoring.svc:9009/metrics | grep -E '^cortex_ingester_(memory|active)_series'
```

Mimir's memory: `kubectl -n kurnik-monitoring top pod` where the
management cluster runs metrics-server, otherwise the kubelet's figures,
`kubectl get --raw /api/v1/nodes/<node>/proxy/metrics/resource | grep
'container_memory_working_set_bytes.*mimir'`. Keep the series under what
Mimir is sized for, and its memory under the limit.

The kurnik developers measure with an end-to-end test that also puts
synthetic load on an installation (`TestMonitoringSizing`,
dev-docs in `test/README.md`).
