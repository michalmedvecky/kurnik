#!/usr/bin/env bash
# Builds what a release publishes, except the appliance (appliance/build.sh):
#
#   scripts/release.sh VERSION OUTPUT-DIR
#
# OUTPUT-DIR/files   the CLI for each platform, SBOMs, SHA256SUMS
# OUTPUT-DIR/images  one archive (docker save) per image
#
# Publishes nothing; .github/workflows/release.yml does, for a version tag.
# Needs Go, Docker and git; SBOMs need syft and are left out without it.
set -euo pipefail

VERSION="${1:?usage: release.sh VERSION OUTPUT-DIR}"
OUT="${2:?usage: release.sh VERSION OUTPUT-DIR}"
[[ "$VERSION" =~ ^(v[0-9]+\.[0-9]+\.[0-9]+(-[0-9a-z.]+)?|dev-[0-9a-f]+)$ ]] ||
  { echo "$VERSION is not a version such as v0.1.0 or v0.1.0-rc.1" >&2; exit 1; }
cd "$(dirname "$0")/.."
# The Proxmox provider's release and commit.
# shellcheck source=appliance/versions.env
. appliance/versions.env
# The CLI's defaults for the operator and the console name it too.
REGISTRY=ghcr.io/michalmedvecky
capmox="$REGISTRY/kurnik-capmox:$VERSION"
[ -z "$(ls -A "$OUT" 2>/dev/null)" ] || { echo "$OUT is not empty" >&2; exit 1; }
mkdir -p "$OUT/files" "$OUT/images"
OUT="$(cd "$OUT" && pwd)"

step() { printf '\n==> %s\n' "$*"; }

step "kurnik $VERSION"
for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
  CGO_ENABLED=0 GOOS="${platform%/*}" GOARCH="${platform#*/}" go build -trimpath \
    -ldflags "-s -w -X main.version=$VERSION -X main.capmoxImage=$capmox" \
    -o "$OUT/files/kurnik-${platform%/*}-${platform#*/}" ./cmd/kurnik
done

step "Images"
make docker-build IMG="$REGISTRY/kurnik-operator:$VERSION"
docker build -t "$REGISTRY/kurnik-console:$VERSION" console/
src="$(mktemp -d)"
trap 'rm -rf "$src"' EXIT
git clone -q --depth 1 --branch "$CAPMOX_REF" https://github.com/ionos-cloud/cluster-api-provider-proxmox "$src/capmox"
[ "$(git -C "$src/capmox" rev-parse HEAD)" = "$CAPMOX_COMMIT" ] ||
  { echo "CAPMOX $CAPMOX_REF is not commit $CAPMOX_COMMIT any more" >&2; exit 1; }
git -C "$src/capmox" apply "$PWD"/patches/capmox-"$CAPMOX_REF"/*.patch
docker build -t "$capmox" "$src/capmox"
docker save -o "$OUT/images/kurnik-operator.tar" "$REGISTRY/kurnik-operator:$VERSION"
docker save -o "$OUT/images/kurnik-console.tar" "$REGISTRY/kurnik-console:$VERSION"
docker save -o "$OUT/images/kurnik-capmox.tar" "$capmox"

if command -v syft >/dev/null; then
  step "SBOMs"
  syft -q scan "file:$OUT/files/kurnik-linux-amd64" -o "spdx-json=$OUT/files/kurnik.spdx.json"
  for f in "$OUT"/images/*.tar; do
    name="$(basename "$f" .tar)"
    syft -q scan "docker-archive:$f" -o "spdx-json=$OUT/files/$name-image.spdx.json"
  done
fi

step "Checksums"
rm -f "$OUT/files/SHA256SUMS"
(cd "$OUT/files" && sha256sum -- * > ../SHA256SUMS && mv ../SHA256SUMS . && cat SHA256SUMS)
