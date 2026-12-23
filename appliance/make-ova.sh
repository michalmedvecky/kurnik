#!/usr/bin/env bash
# Makes the appliance's OVA from its qcow2, for Proxmox's import of a virtual
# machine, which then needs no hardware settings (issue #137). Usage:
#
#   appliance/make-ova.sh IMAGE.qcow2 OUTPUT.ova
#
# The disks are on a SATA controller. Proxmox does not take the type of a
# SCSI controller from an OVF, and its default one has no driver in the
# Ubuntu initramfs (spike S10); SATA is always AHCI, which has. The second
# disk is the empty data disk. Needs qemu-utils and python3, and room for
# another copy of the image.
set -euo pipefail

usage="usage: make-ova.sh IMAGE.qcow2 OUTPUT.ova"
image="$(realpath "${1:?$usage}")"
out="$(realpath -m "${2:?$usage}")"
name="$(basename "$out" .ova)"
work="$(mktemp -d "$(dirname "$out")/ova-XXXXXX")"
trap 'rm -rf "$work"' EXIT
cd "$work"

vmdk() { qemu-img convert -O vmdk -o subformat=streamOptimized "$1" "$2"; }
vmdk "$image" "$name-disk1.vmdk"
qemu-img create -q -f qcow2 data.qcow2 40G
vmdk data.qcow2 "$name-disk2.vmdk"
rm data.qcow2

bytes() { qemu-img info --output=json "$1" | python3 -I -c 'import json, sys; print(json.load(sys.stdin)["virtual-size"])'; }
item() { # ID TYPE NAME [MORE-XML]
  echo "      <Item><rasd:ElementName>$3</rasd:ElementName><rasd:InstanceID>$1</rasd:InstanceID>${4:-}<rasd:ResourceType>$2</rasd:ResourceType></Item>"
}
format="http://www.vmware.com/interfaces/specifications/vmdk.html#streamOptimized"
cat > "$name.ovf" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1"
  xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData"
  xmlns:vssd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData"
  xmlns:vmw="http://www.vmware.com/schema/ovf">
  <References>
    <File ovf:id="file1" ovf:href="$name-disk1.vmdk" ovf:size="$(stat -c %s "$name-disk1.vmdk")"/>
    <File ovf:id="file2" ovf:href="$name-disk2.vmdk" ovf:size="$(stat -c %s "$name-disk2.vmdk")"/>
  </References>
  <DiskSection>
    <Info>Virtual disks</Info>
    <Disk ovf:diskId="vmdisk1" ovf:fileRef="file1" ovf:capacity="$(bytes "$name-disk1.vmdk")" ovf:format="$format"/>
    <Disk ovf:diskId="vmdisk2" ovf:fileRef="file2" ovf:capacity="$(bytes "$name-disk2.vmdk")" ovf:format="$format"/>
  </DiskSection>
  <NetworkSection>
    <Info>Networks</Info>
    <Network ovf:name="VM Network"><Description>Reaches the Proxmox API and the tenant networks</Description></Network>
  </NetworkSection>
  <VirtualSystem ovf:id="kurnik-appliance">
    <Info>kurnik appliance</Info>
    <Name>kurnik-appliance</Name>
    <OperatingSystemSection ovf:id="94" vmw:osType="ubuntu64Guest"><Info>Ubuntu 24.04 64-bit</Info></OperatingSystemSection>
    <VirtualHardwareSection>
      <Info>Virtual hardware</Info>
      <System><vssd:ElementName>Virtual Hardware Family</vssd:ElementName><vssd:InstanceID>0</vssd:InstanceID><vssd:VirtualSystemIdentifier>kurnik-appliance</vssd:VirtualSystemIdentifier><vssd:VirtualSystemType>vmx-19</vssd:VirtualSystemType></System>
$(item 1 3 "4 virtual CPUs" "<rasd:VirtualQuantity>4</rasd:VirtualQuantity>")
$(item 2 4 "6144 MB of memory" "<rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits><rasd:VirtualQuantity>6144</rasd:VirtualQuantity>")
$(item 3 20 "SATA Controller 0" "<rasd:Address>0</rasd:Address><rasd:ResourceSubType>vmware.sata.ahci</rasd:ResourceSubType>")
$(item 4 17 "Hard Disk 1" "<rasd:AddressOnParent>0</rasd:AddressOnParent><rasd:HostResource>ovf:/disk/vmdisk1</rasd:HostResource><rasd:Parent>3</rasd:Parent>")
$(item 5 17 "Hard Disk 2" "<rasd:AddressOnParent>1</rasd:AddressOnParent><rasd:HostResource>ovf:/disk/vmdisk2</rasd:HostResource><rasd:Parent>3</rasd:Parent>")
$(item 6 10 "Network adapter 1" "<rasd:AddressOnParent>7</rasd:AddressOnParent><rasd:AutomaticAllocation>true</rasd:AutomaticAllocation><rasd:Connection>VM Network</rasd:Connection><rasd:ResourceSubType>VmxNet3</rasd:ResourceSubType>")
      <vmw:Config ovf:required="false" vmw:key="firmware" vmw:value="bios"/>
    </VirtualHardwareSection>
  </VirtualSystem>
</Envelope>
EOF
python3 -I -c 'import sys, xml.dom.minidom as x; x.parse(sys.argv[1])' "$name.ovf"
sha256sum --tag "$name.ovf" "$name"-disk?.vmdk | sed 's/ (/(/; s/ = /= /' > "$name.mf"
# The descriptor comes first in an OVA.
tar --format=ustar --owner=0 --group=0 -cf "$out" "$name.ovf" "$name.mf" "$name-disk1.vmdk" "$name-disk2.vmdk"
ls -lh "$out"
