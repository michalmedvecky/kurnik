# Making a release

Owned by team 5. A release is a tag; two workflows build it and a person
publishes it. Nothing is published before that.

| Published | Built by | Signed |
| --- | --- | --- |
| `kurnik` for Linux and macOS, amd64 and arm64; SBOMs; `SHA256SUMS`; `images.txt` with every image's digest | `scripts/release.sh`, `.github/workflows/release.yml` | `SHA256SUMS`, with cosign |
| Images `kurnik-operator`, `kurnik-console` and `kurnik-capmox` (the Proxmox provider with [the patches kurnik carries](../PATCHES.md)) in `ghcr.io/michalmedvecky`, for amd64 | the same | each image, with cosign |
| The appliance, `kurnik-appliance-<version>.qcow2` | `appliance/build.sh`, `.github/workflows/appliance.yml` | the image, with cosign |

A released `kurnik` installs its own release's images without options. The
provider's image is tagged with its release and patches (`v0.9.2-kurnik.3`) and
pushed once: raise the number in `appliance/versions.env` whenever a patch
changes.

Every pull request that touches these files runs the build and tries the
result, without the steps that publish.

## Steps

1. On `main`, the latest runs of *End-to-end on nested Proxmox*, *Appliance*,
   *Kubernetes conformance* and *Release* (start it by hand) are green.
2. Merge what the release changes in the docs: `docs/install.md` step 4 (download
   instead of build), `docs/appliance.md`, `README.md`, the supported versions in
   `SECURITY.md`.
3. Tag a candidate first and install from it: `git tag -s v0.1.0-rc.1`, push the
   tag. Both workflows add their files to one draft release.
4. **First release only:** GitHub makes new packages private. Open each of the
   three on the owner's *Packages* page and make it public, or nobody can pull
   the images.
5. Install from the draft's files on a real Proxmox, with nothing but `docs/`.
   Check a signature as below.
6. Tag the release, write its notes in the draft, publish it.

## Checking a signature

```shell
id='^https://github.com/michalmedvecky/kurnik/\.github/workflows/release\.yml@refs/tags/v'
issuer=https://token.actions.githubusercontent.com
cosign verify-blob --bundle SHA256SUMS.sigstore.json --certificate-identity-regexp "$id" \
  --certificate-oidc-issuer "$issuer" SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
cosign verify --certificate-identity-regexp "$id" --certificate-oidc-issuer "$issuer" \
  ghcr.io/michalmedvecky/kurnik-operator:v0.1.0
```
