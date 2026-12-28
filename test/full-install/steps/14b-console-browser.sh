#!/usr/bin/env bash
# Step 12 in a browser: as the administrator and as an owner of team-a.
set -u
. ~/kurnik-install/lib.sh
here=$(cd "$(dirname "$0")/../browser" && pwd)
cd ~/kurnik-install || exit 1
# An owner's client certificate, as the quick start's context team-a-owner.
openssl req -new -newkey rsa:2048 -nodes -keyout owner.key -out owner.csr -subj "/O=team-a-admins/CN=owner-a" 2>/dev/null
kubectl create -f - <<Y
apiVersion: certificates.k8s.io/v1
kind: CertificateSigningRequest
metadata: {name: owner-a}
spec:
  request: $(base64 -w0 < owner.csr)
  signerName: kubernetes.io/kube-apiserver-client
  usages: [client auth]
Y
kubectl certificate approve owner-a
signed() { kubectl get csr owner-a -o jsonpath='{.status.certificate}' | base64 -d > owner.crt; [ -s owner.crt ]; }
until_ok 60 signed || bad "the owner's certificate was not signed"
kubectl config set-credentials owner-a --client-certificate="$PWD/owner.crt" --client-key="$PWD/owner.key" >/dev/null
kubectl config set-context team-a-owner --cluster=kind-kurnik --user=owner-a >/dev/null
image=(--image kurnik-console:dev); [ -z "${RELEASE:-}" ] || image=()
logged console2 kurnik console "${image[@]}" --context kind-kurnik --context team-a-owner || skip "kurnik console with two contexts"
URL=$(console_url console2)
[ -n "$URL" ] || skip "kurnik console, expected its address, got none"
logged npm npm --prefix "$here" ci --no-audit --no-fund || skip "puppeteer"
OUT=~/transcripts/console URL=$URL CLASS=$CLASS KUBE=$KUBE timeout 15m node "$here/open.mjs"; rc=$?
[ $rc = 0 ] || bad "the browser's checks (above)"
kurnik console --stop
exit 0
