#!/usr/bin/env bash
# Renders kamaji.yaml, which kurnik init --hosted applies, from Kamaji's chart
# at the pinned release. Needs git, helm and python3 with PyYAML.
# To move to another release set both values; the digest is the image index's:
#   docker buildx imagetools inspect clastix/kamaji:<release>
set -euo pipefail
KAMAJI=26.12.4-edge
DIGEST=sha256:c9dca98417c0c780d37df03d0e904712241bb621c04945f03a4dc62589ee7063
cd "$(dirname "$0")"
src="$(mktemp -d)"
trap 'rm -rf "$src"' EXIT
git clone -q --depth 1 --branch "$KAMAJI" -c advice.detachedHead=false https://github.com/clastix/kamaji "$src/kamaji"
chart="$src/kamaji/charts/kamaji"
# Without the shared etcd (each cluster gets its own) its subchart is not needed.
rm -f "$chart/Chart.lock"
sed -i '/^dependencies:/,/condition:/d' "$chart/Chart.yaml"
{
  echo "# Kamaji $KAMAJI (Apache-2.0, https://github.com/clastix/kamaji), rendered by render.sh. Do not edit."
  helm template kamaji "$chart" -n kamaji-system --kube-version 1.36.0 --include-crds \
    --set kamaji-etcd.deploy=false --set defaultDatastoreName= --set telemetry.disabled=true \
    --set "image.tag=$KAMAJI@$DIGEST" --set image.pullPolicy=IfNotPresent \
    --set resources.limits.memory=300Mi --set resources.limits.cpu=1 --set resources.requests.memory=64Mi |
    python3 -c '
import sys, yaml

def strip(schema):
    """Drops the descriptions of a CRD schema: most of the file, and the API server does not need them."""
    if isinstance(schema, list):
        for s in schema:
            strip(s)
    if isinstance(schema, dict):
        if isinstance(schema.get("description"), str):
            del schema["description"]
        for s in schema.values():
            strip(s)

for doc in yaml.safe_load_all(sys.stdin):
    if not doc:
        continue
    if doc["kind"] == "CustomResourceDefinition":
        for v in doc["spec"]["versions"]:
            strip(v["schema"])
    print("---")
    print(yaml.safe_dump(doc, sort_keys=False, width=1000), end="")
'
} > kamaji.yaml
