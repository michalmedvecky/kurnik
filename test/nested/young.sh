#!/usr/bin/env bash
# Spike for #274: what the control-plane node knows about its address.
in='date -u; ip -br a | head -8
echo "== kube-vip containers"; for f in /var/log/pods/kube-system_kube-vip*/kube-vip/*.log; do echo "-- $f"; cut -c1-330 $f | grep -v "broadcast" | head -70; done
echo "== kubelet"; journalctl -u kubelet --no-pager -o short-iso-precise 2>/dev/null | grep -iE "kube-vip|SyncLoop (ADD|REMOVE|DELETE|UPDATE).*file|Started kubelet|Stopp" | cut -c1-330 | head -60
echo "== network and restarts"; journalctl --no-pager -o short-iso-precise 2>/dev/null | grep -iE "systemd-networkd|netplan|cloud-init.*(finished|running)|Reloading|sed " | tail -45 | cut -c1-220
echo "== etcd slow"; grep -h "took too long\|slow fdatasync\|leader failed" /var/log/pods/kube-system_etcd*/etcd/*.log 2>/dev/null | cut -c1-260 | sort | tail -25
echo "== containers"; crictl ps -a 2>/dev/null | cut -c1-200'
sudo docker exec pve sh -c 'for id in $(qm list | awk "\$1 >= 7100 && \$3 == \"running\" {print \$1}"); do
  qm config $id | grep -q "name:.*-cp-" || { echo "VM $id: $(qm config $id | grep ^name)"; continue; }
  echo "== VM $id"; timeout 60 qm guest exec $id --timeout 50 -- sh -c "$(echo "$1" | base64 -d)" | perl -MJSON -0777 -ne "print eval { decode_json(\$_)->{q(out-data)} } // \$_"
done' sh "$(echo "$in" | base64 -w0)"
