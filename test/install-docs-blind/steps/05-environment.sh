#!/usr/bin/env bash
# install.md step 5: describe the environment.
set -u
. ~/kurnik-install/lib.sh
cd ~/kurnik-install || exit 1
cat > environment.yaml <<'EOF'
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: lab
spec:
  endpoint:
    urls: [https://192.0.2.10:8006]
    insecureSkipVerify: true        # or caBundle: <PEM of the API's CA>
  nodes: [pve]
  templatePool: kurnik-images
  storage: [ci-thin]
  network:
    zone: kurnik
    dnsServers: [1.1.1.1]
  vmidRange: { start: 7100, end: 7999 }
EOF
if [ -s environment.yaml ]; then ok "environment.yaml written (the page has no check for this step)"; fi
