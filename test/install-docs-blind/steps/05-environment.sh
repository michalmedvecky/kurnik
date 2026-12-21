#!/usr/bin/env bash
# Step 5: environment.yaml. The page has no check here.
set -u
. ~/kurnik-install/lib.sh
cat > ~/kurnik-install/environment.yaml <<'EOF'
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
ok "environment.yaml written"
exit 0
