# Contract: cluster classes

The draft of this contract ([#16](https://github.com/michalmedvecky/kurnik/pull/16))
was never merged. The classes were built from it and are now the source. Older
class files still name this page. Where each part lives:

| Part | Where |
| --- | --- |
| Class variables, their types and defaults | the schema in the class files, [classes/](../../classes/README.md) |
| Names and releases of classes | decisions [0018](../decisions/0018-class-names-carry-the-release.md) and [0033](../decisions/0033-class-releases-never-change.md) |
| Moving a cluster to a newer class | [decision 0038](../decisions/0038-class-moves.md) |
| The variable `kurnik` with platform values | [decision 0042](../decisions/0042-api-choices-of-2026-12-10.md) |
| The class `hosted` | [proposal 0003](../proposals/0003-class-hosted.md), [decision 0037](../decisions/0037-hosted-endpoints-and-quota.md) |

The draft had more variables, which are not built: `zone`, `controlPlaneStorage`
and `workerStorage`, `loadBalancerAddressCount`, `registryMirror` (the offline
bundle needs one, [#231](https://github.com/michalmedvecky/kurnik/issues/231)),
`sshAuthorizedKeys` and `datastore`. Its `networkMode` became `nativeRouting`.
