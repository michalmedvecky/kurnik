#!/usr/bin/env bash
# Step 3: routes to the tenant subnets.
set -u
. ~/kurnik-install/lib.sh
sudo ip route replace 198.51.100.0/24 via 192.0.2.10
sudo ip route replace 203.0.113.0/24 via 192.0.2.10
sudo tee /etc/systemd/system/kurnik-routes.service >/dev/null <<'EOF'
[Unit]
Description=Routes to the kurnik tenant subnets
Wants=network-online.target
After=network-online.target
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/ip route replace 198.51.100.0/24 via 192.0.2.10
ExecStart=/usr/sbin/ip route replace 203.0.113.0/24 via 192.0.2.10
[Install]
WantedBy=multi-user.target
EOF
if sudo systemctl daemon-reload && logged routes-service sudo systemctl enable --now kurnik-routes.service; then
  ok "kurnik-routes.service: $(systemctl is-active kurnik-routes.service)"
else bad "kurnik-routes.service, expected it to start"; fi
# DEVIATION: the page says to let port 30443 through this host's firewall, without a command.
if command -v ufw >/dev/null && sudo ufw status | grep -q '^Status: active'; then
  logged ufw sudo ufw allow 30443/tcp && echo "ufw is active: opened 30443/tcp"
fi
for a in 198.51.100.20 203.0.113.20; do
  r=$(ip route get $a | head -n 1)
  case $r in *"via 192.0.2.10 "*) ok "route: $r";; *) bad "route to $a, expected 'via 192.0.2.10', got '$r'";; esac
done
exit 0
