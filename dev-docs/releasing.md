# Making a release

Owned by team 5. A release is a tag; two workflows build it, push and sign the
images and draft the GitHub release. A person publishes the draft. The images
can be pulled from the moment they are pushed (once the packages are public),
and the signatures are in Sigstore's public log.

| Published | Built by | Signed |
| --- | --- | --- |
| `kurnik` for Linux and macOS, amd64 and arm64; SBOMs; `SHA256SUMS`; `images.txt` with every image's digest | `scripts/release.sh`, `.github/workflows/release.yml` | `SHA256SUMS`, with cosign |
| Images `kurnik-operator`, `kurnik-console` and `kurnik-capmox` (the Proxmox provider with [the patches kurnik carries](../PATCHES.md)) in `ghcr.io/michalmedvecky`, for amd64 | the same | each image, with cosign |
| The appliance, `kurnik-appliance-<version>.qcow2` and `.ova`, only when the repository variable `PUBLISH_APPLIANCE` is `true` | `appliance/build.sh`, `appliance/make-ova.sh`, `.github/workflows/appliance.yml` | each file, with cosign |

The appliance contains a modified Ubuntu, and the product owner has not decided
yet whether kurnik may publish it ([decision 0041](decisions/0041-scope-of-0.1.md)).
Until then a tag builds and tests it without attaching it.

A released `kurnik` installs its own release's images without options. The images
are for amd64, so the management host is too; the other builds of the CLI are
for commands that only talk to an API, such as `kurnik image import` and
`kurnik cluster restore`.

A tag that is not on `main` is refused, and so is one whose release is published:
make a new tag instead. A draft can be built again.

Every pull request that touches these files runs the build and tries the
result, without the steps that publish.

## Once, by the repository's owner

- In the settings, give the environment `release` a required reviewer, and
  protect tags `v*` with a ruleset.
- After the first tag: GitHub makes new packages private. Open the three on the
  owner's *Packages* page and make them public, or nobody can pull the images.

## Steps

1. On `main`, the latest runs of *End-to-end on nested Proxmox*, *Appliance*,
   *Kubernetes conformance* and *Release* (start it by hand) are green.
2. Merge what the release changes in the docs: `docs/install.md` step 4 (download
   instead of build), `docs/appliance.md`, `README.md`, the supported versions in
   `SECURITY.md`.
3. Tag a candidate first: `git tag -s v0.1.0-rc.1`, push the tag. *Release*
   makes a draft, marked as a pre-release, and adds its files; *Appliance* adds
   its own to it only with `PUBLISH_APPLIANCE`, and then has to end before you publish.
   Write its notes, publish it, and make the packages public: the docs download
   from the published release, and a draft's files need a login.
4. Run *Full install* on the tag, with the input `release` set to it: it
   downloads the published candidate instead of building. Then install it on a
   real Proxmox, with nothing but `docs/`.
   Check a signature as below.
5. Tag the release, write its notes in the draft, publish it.

## Checking a signature

With cosign 3, for v0.1.0:

```shell
id=https://github.com/michalmedvecky/kurnik/.github/workflows/release.yml@refs/tags/v0.1.0
issuer=https://token.actions.githubusercontent.com
cosign verify-blob --bundle SHA256SUMS.sigstore.json --certificate-identity "$id" \
  --certificate-oidc-issuer "$issuer" SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
cosign verify --certificate-identity "$id" --certificate-oidc-issuer "$issuer" \
  ghcr.io/michalmedvecky/kurnik-operator:v0.1.0
```
