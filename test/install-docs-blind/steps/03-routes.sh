#!/usr/bin/env bash
# install.md step 3: route the tenant subnets.
set -u
. ~/kurnik-install/lib.sh
echo "to the node: $(ip route get 192.0.2.10 | head -1)"
if [ "$(ip -o route get 192.0.2.10 | grep -c ' src 192.0.2.1 ')" = 1 ]; then ok "this host reaches the node from 192.0.2.1"; else bad "source address to the node" 192.0.2.1 "$(ip -o route get 192.0.2.10)"; fi
sudo ip route replace 198.51.100.0/24 via 192.0.2.10 || exit 1
sudo ip route replace 203.0.113.0/24 via 192.0.2.10 || exit 1
# DEVIATION: the page says to make the routes permanent but not how. A oneshot unit works whatever
# manages the interface (it may be a bridge netplan does not know), so no netplan file is touched.
sudo tee /etc/systemd/system/kurnik-routes.service >/dev/null <<'EOF'
[Unit]
Description=Routes to kurnik tenant subnets
Wants=network-online.target
After=network-online.target
[Service]
Type=oneshot
RemainAfterExit=yes
Restart=on-failure
RestartSec=10
ExecStart=/usr/sbin/ip route replace 198.51.100.0/24 via 192.0.2.10
ExecStart=/usr/sbin/ip route replace 203.0.113.0/24 via 192.0.2.10
[Install]
WantedBy=multi-user.target
EOF
sudo systemctl daemon-reload && sudo systemctl enable --now kurnik-routes.service 2>&1 | tail -1
eq "routes unit" active "$(systemctl is-active kurnik-routes.service)"
for ip in 198.51.100.20 203.0.113.20; do has "route to $ip via the node" "via 192.0.2.10" "$(ip route get $ip 2>&1)"; done
# "Let that port through any firewall on this host": look only, no command on the page.
echo "ufw: $(sudo ufw status 2>/dev/null | head -1)"
echo "iptables INPUT: $(sudo iptables -S INPUT 2>/dev/null | head -1)"
