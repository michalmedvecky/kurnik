# Contract: the kurnik.run API

The draft of this contract ([#15](https://github.com/michalmedvecky/kurnik/pull/15))
was never merged. The API was built from it and is now the source. Where each
part lives:

| Part | Where |
| --- | --- |
| Kinds, fields, defaults | the Go types in [api/v1alpha1](../../api/README.md) and the CRDs made from them |
| Names of conditions, reasons, labels and annotations | [conventions](../conventions.md) |
| What the admission webhooks refuse | [internal/webhook](../../internal/webhook/README.md) |
| What the console reads | [console-api.md](console-api.md) |
| Volumes and the disk quota | [internal/volumeguard](../../internal/volumeguard/README.md) |
| Choices of the product owner on fields and access | [decision 0042](../decisions/0042-api-choices-of-2026-12-10.md) |

Volumes that outlive their cluster were in the draft and are not built
([#235](https://github.com/michalmedvecky/kurnik/issues/235)).
