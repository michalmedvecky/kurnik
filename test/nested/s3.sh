#!/usr/bin/env bash
# Runs an S3 store next to the management cluster, not in it, as a site has
# one of its own: http://192.0.2.1:8333, bucket "site-kurnik" and a key that
# is allowed in that bucket only. Run after pve-up.sh, which makes that
# address. Writes the key to $WORK/s3-credentials for kurnik init.
set -euo pipefail

WORK="${WORK:-/mnt/kurnik-ci}"
ADDRESS=192.0.2.1
BUCKET=site-kurnik
# The version kurnik bundles: one image to keep up to date.
IMAGE="$(sed -n 's/^ *image: *//p' "$(dirname "$0")/../../config/monitoring/object-store/seaweedfs.yaml")"

mkdir -p "$WORK/s3"
secret="$(openssl rand -hex 20)"
(umask 077 && echo "site-key:$secret" > "$WORK/s3-credentials")
cat > "$WORK/s3/s3.json" <<EOT
{"identities": [{"name": "site", "credentials": [{"accessKey": "site-key", "secretKey": "$secret"}],
  "actions": ["Read:$BUCKET", "Write:$BUCKET", "List:$BUCKET", "Tagging:$BUCKET"]}]}
EOT
docker run -d --name kurnik-s3 --restart=always -p "$ADDRESS:8333:8333" -v "$WORK/s3:/config:ro" "$IMAGE" \
  server -dir=/data -ip=127.0.0.1 -ip.bind=0.0.0.0 -volume.max=0 -master.volumeSizeLimitMB=1024 \
  -s3 -s3.port=8333 -s3.config=/config/s3.json >/dev/null
for _ in $(seq 60); do
  # Its shell ends with 0 also when a command in it failed.
  if echo "s3.bucket.list" | docker exec -i kurnik-s3 weed shell 2>/dev/null | grep -w "$BUCKET" >/dev/null; then
    echo "S3 store ready at http://$ADDRESS:8333, bucket $BUCKET"
    exit 0
  fi
  echo "s3.bucket.create -name $BUCKET" | docker exec -i kurnik-s3 timeout 20 weed shell >/dev/null 2>&1 || true
  sleep 2
done
docker logs --tail 40 kurnik-s3 >&2
exit 1
