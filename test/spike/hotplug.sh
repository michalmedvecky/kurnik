#!/bin/bash
# SPIKE for #260, never merge. Runs inside Proxmox. Hotplugs a disk into VM
# $1 again and again, the way the CSI plugin does, until $3 (epoch seconds).
# $2: "same" keeps the VM running, "fresh" restarts it before each hotplug.
# $4: iothread 1 or 0.
id=$1 mode=$2 end=$3 iothread=${4:-1} n=0 bad=0
exec 2>&1
g() { timeout 90 qm guest exec "$id" --timeout 80 -- sh -c "$1" 2>/dev/null |
  perl -MJSON -0777 -ne 'my $r = eval { decode_json($_) } or exit; print $r->{q(out-data)} // ""; print $r->{q(err-data)} // ""'; }
up() { for _ in $(seq 150); do qm guest cmd "$id" ping >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }
look='lsblk -o NAME,SIZE,WWN,SERIAL,HCTL; ls -l /dev/disk/by-id | grep wwn; echo "-- hosts"; for h in /sys/class/scsi_host/host*; do echo "$h $(cat $h/proc_name) $(readlink -f $h | cut -c1-120)"; done; echo "-- pci"; lspci -nn 2>/dev/null | grep -i scsi; for d in /sys/bus/pci/devices/*; do echo "$(basename $d) $(cat $d/vendor $d/device | tr "\n" " ") $(basename "$(readlink $d/driver)")"; done | grep 1af4; echo "-- kernel"; dmesg | tail -25'
vol=$(pvesm alloc ci-thin 9000 "vm-9000-pvc-$id" 1G | sed -n "s/.*'\(.*\)'.*/\1/p"); echo "VM $id $mode iothread=$iothread: $vol"
up || { echo "VM $id: no agent"; exit 1; }
sleep 30
while [ "$(date +%s)" -lt "$end" ]; do
  n=$((n+1))
  if [ "$mode" = fresh ]; then
    qm stop "$id" >/dev/null; qm start "$id" >/dev/null; up || { echo "VM $id #$n: no agent after start"; continue; }
    sleep $((RANDOM % 60))
  fi
  wwn=5$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-15)
  t0=$(date +%s.%N)
  out=$(qm set "$id" --scsi1 "$vol,wwn=0x$wwn,iothread=$iothread,backup=0,replicate=0" 2>&1) || { echo "VM $id #$n: attach failed: $out"; qm set "$id" --delete scsi1 >/dev/null 2>&1; sleep 5; continue; }
  t1=$(date +%s.%N)
  got=$(g "for i in \$(seq 300); do [ -e /dev/disk/by-id/wwn-0x$wwn ] && { echo found \$i; exit; }; sleep 0.1; done; echo missing")
  case "$got" in
  found*) echo "$got" | awk -v id="$id" '$2 > 20 {print "VM " id ": slow, " $2/10 " s"}' ;;
  *) bad=$((bad+1)); echo "===== VM $id #$n: NOT FOUND ($got), wwn $wwn, attach $t0 to $t1"
     qm config "$id" --current | grep scsi; qm pending "$id" | grep scsi1
     echo "info pci" | timeout 10 qm monitor "$id" 2>/dev/null | grep -iA6 "scsi" | grep -E "Bus|id " ; echo "info block" | timeout 10 qm monitor "$id" 2>/dev/null | grep -A2 scsi1
     g "$look"
     echo "--- after a scan of every SCSI host"; g 'for h in /sys/class/scsi_host/host*/scan; do echo "- - -" > $h; done; sleep 3; lsblk -o NAME,SIZE,WWN,HCTL; dmesg | tail -5'
     echo "--- after a scan of PCI"; g 'echo 1 > /sys/bus/pci/rescan; sleep 3; lsblk -o NAME,SIZE,WWN,HCTL; dmesg | tail -8'
     echo "=====" ;;
  esac
  out=$(qm set "$id" --delete scsi1 2>&1) || echo "VM $id #$n: detach: $out"
  if qm pending "$id" | grep -q scsi1; then echo "VM $id #$n: detach pending, restart"; qm stop "$id"; qm start "$id"; up; fi
  qm config "$id" | sed -n 's/^\(unused[0-9]*\):.*/\1/p' | while read -r u; do sed -i "/^$u:/d" "/etc/pve/qemu-server/$id.conf"; done
  sleep "0.$((RANDOM % 10))"
done
echo "RESULT VM $id $mode iothread=$iothread: $n hotplugs, $bad not found"
