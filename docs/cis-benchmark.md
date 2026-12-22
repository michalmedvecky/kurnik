# CIS Kubernetes Benchmark

What the [CIS Kubernetes Benchmark](https://www.cisecurity.org/benchmark/kubernetes)
says about a new cluster of each class, before anything of yours runs in it.
Use it to answer an auditor, and to see what is left for you to decide.

| | |
| --- | --- |
| Classes | `standard-v0.6.0` with Ubuntu and with Flatcar nodes, `hosted-v0.2.0` |
| Benchmark | `cis-2.0`, the newest that kube-bench has. It is written for Kubernetes 1.34 and 1.35; these clusters run 1.36 and 1.37 |
| Tool | [kube-bench](https://github.com/aquasecurity/kube-bench) v0.17.0 |

The end-to-end suite runs the benchmark on every change of the code and
compares it with the table below. A check that begins to fail, or a row that is
no longer true, fails the suite. Ubuntu and Flatcar nodes give the same results.

## What does not pass

Every check that is not in this table passes. The verdicts:

- **gap**: a real weakness of the class, to be fixed in a later release.
- **accepted**: kurnik does it differently on purpose.
- **not applicable**: the check looks for something these clusters do not have.
- **yours**: depends on what you run in the cluster and whom you let in. The
  benchmark has no automatic test for most of these.

| Checks | Class | Verdict | Why |
| --- | --- | --- | --- |
