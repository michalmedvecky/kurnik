#!/usr/bin/env bash
# Runs an S3 store next to the management cluster, not in it, as a site has
# one of its own: https://192.0.2.1:8333, bucket "site-kurnik", region
# "garage". It is Garage, another product than the store kurnik bundles, and
# strict about the region; nginx before it speaks TLS, with a certificate of
# a CA nobody else knows. Run after pve-up.sh, which makes that address.
# Writes the key to $WORK/s3-credentials and the CA to $WORK/s3-ca.crt, for
# kurnik init.
set -euo pipefail

WORK="${WORK:-/mnt/kurnik-ci}"
ADDRESS=192.0.2.1
BUCKET=site-kurnik
GARAGE=docker.io/dxflrs/garage:v2.6.0@sha256:4b5a318fc9fe2fbec5d3af590eeafe05d83492e6411266fa0b9e215c20264013
NGINX=docker.io/library/nginx:stable-alpine@sha256:83cc137be6094da4a311e2882a048eb15d463ff06250f4c05dd611d27468bdce

d="$WORK/s3"
mkdir -p "$d"
access="GK$(openssl rand -hex 12)" secret="$(openssl rand -hex 32)"
(umask 077 && echo "$access:$secret" > "$WORK/s3-credentials")

openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=site CA" -keyout "$d/ca.key" -out "$WORK/s3-ca.crt" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=site S3" -keyout "$d/tls.key" -out "$d/tls.csr" 2>/dev/null
openssl x509 -req -in "$d/tls.csr" -CA "$WORK/s3-ca.crt" -CAkey "$d/ca.key" -CAcreateserial -days 2 -out "$d/tls.crt" \
  -extfile <(echo "subjectAltName=IP:$ADDRESS") 2>/dev/null

cat > "$d/garage.toml" <<EOT
metadata_dir = "/data/meta"
data_dir = "/data/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "127.0.0.1:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "$(openssl rand -hex 32)"
[s3_api]
s3_region = "garage"
api_bind_addr = "127.0.0.1:3900"
EOT
# The signature covers the Host header, so it goes on as it came.
cat > "$d/nginx.conf" <<'EOT'
events {}
http {
  server {
    listen 443 ssl;
    ssl_certificate /tls/tls.crt;
    ssl_certificate_key /tls/tls.key;
    client_max_body_size 0;
    location / {
      proxy_pass http://127.0.0.1:3900;
      proxy_set_header Host $http_host;
      proxy_http_version 1.1;
      proxy_request_buffering off;
      proxy_buffering off;
    }
  }
}
EOT
docker run -d --name kurnik-s3 --restart=always -p "$ADDRESS:8333:443" -v "$d/garage.toml:/etc/garage.toml:ro" -v /data \
  -e "GARAGE_DEFAULT_ACCESS_KEY=$access" -e "GARAGE_DEFAULT_SECRET_KEY=$secret" -e "GARAGE_DEFAULT_BUCKET=$BUCKET" \
  "$GARAGE" /garage server --single-node --default-bucket >/dev/null
docker run -d --name kurnik-s3-tls --restart=always --network container:kurnik-s3 \
  -v "$d/nginx.conf:/etc/nginx/nginx.conf:ro" -v "$d/tls.crt:/tls/tls.crt:ro" -v "$d/tls.key:/tls/tls.key:ro" "$NGINX" >/dev/null
for _ in $(seq 60); do
  # Without a key the store answers 403, once it serves.
  if [[ $(curl -s --cacert "$WORK/s3-ca.crt" -o /dev/null -w '%{http_code}' "https://$ADDRESS:8333/$BUCKET") == 403 ]] &&
    docker exec kurnik-s3 /garage bucket info "$BUCKET" >/dev/null 2>&1; then
    echo "S3 store ready at https://$ADDRESS:8333, bucket $BUCKET"
    exit 0
  fi
  sleep 2
done
docker logs --tail 40 kurnik-s3 >&2
docker logs --tail 40 kurnik-s3-tls >&2
exit 1
