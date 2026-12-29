#!/usr/bin/env bash
# Runs a small OpenID Connect provider (Dex) next to the management cluster,
# not in it, so it outlives the restore test: https://192.0.2.1:5556/dex,
# with a CA made here. Run after pve-up.sh, which makes that address; ADDRESS
# names another one of this machine.
#
# Three users with the password "password", which only this throwaway machine
# and its test tenants can reach: owner@example.com in the group ci-owners,
# other@example.com in ci-others, admin@example.com in ci-admins. Writes the
# CA certificate to $WORK/idp-ca.crt.
set -euo pipefail

WORK="${WORK:-/mnt/kurnik-ci}"
ADDRESS="${ADDRESS:-192.0.2.1}"
IMAGE=ghcr.io/dexidp/dex:v2.46.1@sha256:65b72ca0f4b0bf6d4ada84ec21da8851782563404ac7b8f926923d27ceced9ab

mkdir -p "$WORK/idp"
cd "$WORK/idp"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=kurnik CI identity provider" \
  -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" \
  -keyout ca.key -out ../idp-ca.crt 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=$ADDRESS" -keyout tls.key -out tls.csr 2>/dev/null
openssl x509 -req -in tls.csr -CA ../idp-ca.crt -CAkey ca.key -CAcreateserial -days 2 -out tls.crt \
  -extfile <(printf 'subjectAltName=IP:%s\nextendedKeyUsage=serverAuth\n' "$ADDRESS") 2>/dev/null
rm ca.key
chmod 644 tls.key # Dex runs as another user in its container.

# The hash is bcrypt of "password", from Dex's own example configuration.
hash='$2a$10$2b2cU8CPhOTaGrs1HRQuAueS7JTT5ZHsHSzYiFPm1leZck7Mc8T4W'
cat > config.yaml <<EOT
issuer: https://$ADDRESS:5556/dex
storage: {type: memory}
web: {https: "0.0.0.0:5556", tlsCert: /idp/tls.crt, tlsKey: /idp/tls.key}
oauth2: {grantTypes: [password, authorization_code], passwordConnector: local, skipApprovalScreen: true}
staticClients:
- {id: kubernetes, name: kubernetes, secret: kubernetes, redirectURIs: ["http://localhost:8000"]}
# The client of a tenant that has one of its own (Tenant.spec.oidcClientID).
- {id: kubernetes-tenant, name: tenant, secret: tenant, redirectURIs: ["http://localhost:8000"]}
# The web console in the management cluster: a browser, so without a secret.
- {id: kurnik-console, name: console, public: true, redirectURIs: ["https://$ADDRESS:30444/oidc-callback"]}
enablePasswordDB: true
staticPasswords:
- {email: owner@example.com, username: owner, userID: "1", groups: [ci-owners], hash: "$hash"}
- {email: other@example.com, username: other, userID: "2", groups: [ci-others], hash: "$hash"}
- {email: admin@example.com, username: admin, userID: "3", groups: [ci-admins], hash: "$hash"}
EOT
docker run -d --name kurnik-idp --restart=always -p "$ADDRESS:5556:5556" -v "$PWD:/idp:ro" \
  "$IMAGE" dex serve /idp/config.yaml >/dev/null
for _ in $(seq 30); do
  if curl -fsS -m 3 --cacert "$WORK/idp-ca.crt" "https://$ADDRESS:5556/dex/.well-known/openid-configuration" \
    >/dev/null 2>&1; then
    echo "identity provider ready at https://$ADDRESS:5556/dex"
    exit 0
  fi
  sleep 2
done
docker logs kurnik-idp >&2
exit 1
