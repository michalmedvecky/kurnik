# Install with the appliance

The kurnik appliance is a VM image that holds everything kurnik needs. You
import it into Proxmox VE, start it, and finish the install in a web wizard
in your browser. You need no environment file, and no workstation tools for
kurnik itself; node templates still come from a workstation (below).

The appliance runs kurnik's management cluster. That cluster holds every
tenant's Proxmox tokens, so treat the appliance VM like a Proxmox
administrator account (see [Security](#security)).

The image comes with each [release](https://github.com/michalmedvecky/kurnik/releases);
the newest is `v0.1.0-rc.1`, a release candidate to try. To build the image
yourself, see [`appliance/README.md`](../appliance/README.md).

## What you need

On Proxmox VE 9.2 or later, with `libpve-access-control` 9.2.3 or later on
every node:

- a block of free VMIDs for clusters (the wizard suggests one);
- an SDN zone of type Simple for the tenant networks;
- a shared storage for VM disks;
- the datacenter firewall on (Datacenter, Firewall, Options, Firewall: Yes).
  Check its input policy first, as the
  [quick start](poc-quickstart.md#what-you-need) explains;
- a node template per Kubernetes version, in a pool such as
  `kurnik-images`. The appliance does not make one yet: build and import it
  from a workstation as [Node templates](poc-quickstart.md#node-templates)
  describes, after the install (see [the end of step 6](#node-template)).
  Without one, kurnik installs but cannot make clusters;
- a storage with the content type Import (Datacenter, Storage, the storage,
  Content), to upload the image to;
- an address for the appliance on a network that reaches the Proxmox API
  (port 8006) and the tenant networks. DHCP works. Without it, give the
  address in a cloud-init drive (below), or set it on the VM console:
  without DHCP or a cloud-init drive, the console (tty1) asks for an
  address, gateway, DNS and optionally an SSH key about a minute after
  boot. The appliance keeps them on its data disk, so they survive an
  upgrade. `sudo kurnik-appliance-network` opens the dialog again, and
  `sudo kurnik-appliance-network --reset && sudo reboot` hands the network
  back to the cloud-init drive or, without one, to DHCP;
- outbound HTTPS and DNS from the appliance to the internet (GitHub and
  public container registries, Ubuntu's mirrors), for the install, every
  upgrade and security updates;
- a pool that only Proxmox administrators can reach, for the appliance VM,
  for example `kurnik-admin` (`pveum pool add kurnik-admin`). A pool
  restricts nothing by itself: anyone with a role on `/`, `/vms`,
  `/pool/kurnik-admin` or the VM reaches the appliance. Check with
  `pveum acl list` that only administrators have roles on those paths.

## 1. Create the VM

1. In the resource tree, open the Import storage under a node (for example
   *local (node1)*), select *Import*, then *Download from URL*. Paste the URL
   of `kurnik-appliance-<version>.qcow2`. Under *Advanced*, set *Hash
   algorithm* to SHA-256 and paste the checksum from the release page into
   *Checksum*. If you built the image yourself, use *Upload* instead of
   *Download from URL*, with the checksum in the `.sha256` file beside it.
2. *Create VM*, with these settings:
   - **General:** a VMID outside the range kurnik will use, and as
     *Resource Pool* the administrators-only pool. Put it in that pool **before the first
     start**: whoever can open the VM's console can install kurnik.
   - **OS:** Do not use any media.
   - **System:** SCSI controller *VirtIO SCSI single*; tick *Qemu Agent*.
   - **Disks:** delete the proposed disk. Add the first disk with *Import*
     from the Import storage, the uploaded qcow2. Add a second, empty disk of
     40 GiB. The appliance keeps all its state on the second disk.
   - **CPU and memory:** 4 cores, Memory (MiB) 6144.
   - **Network:** *VirtIO*, on a bridge of the network that reaches the
     Proxmox API and the tenant networks; tick *Firewall* (see
     [Firewall](#security)).
3. Hardware, Add, *CloudInit Drive*. Then under Cloud-Init, leave *User*
   empty (the appliance's user is `kurnik`), set your public SSH key, and,
   without DHCP, IP Config (address/prefix and gateway) and DNS. You need
   the SSH key to work with kurnik after the install.
4. Start the VM.

With the OVA (`kurnik-appliance-<version>.ova`) you skip these settings, but
the import takes a few minutes instead of seconds. Proxmox extracts it on a
file-based storage with the content type *Disk image*: add that to the Import
storage, or choose another one as *Import Working Storage* in the dialog.
Download it the same way, select it in the Import storage, press *Import*,
and choose the storage, the bridge and, on the General tab, a VMID outside
the range kurnik will use. The OVA brings 4 cores, 6 GiB of memory and both
disks. Before the first start:

- put the VM into the administrators-only pool: Datacenter, Permissions,
  Pools, the pool, Members, Add, Virtual Machine;
- under Hardware, edit the network card and tick *Firewall*;
- add the CloudInit drive of step 3 with your SSH key. You need it to sign in
  over SSH, which [importing the node template](#node-template) uses, and to
  give an address where there is no DHCP. Without the drive and without DHCP,
  the console asks for both; with DHCP and no drive, nobody can sign in until
  you add one;
- under Options, turn *QEMU Guest Agent* on.

The same as steps 1 to 4 from a node's shell. VMID 7050, storage `shared`,
import storage `local`, pool `kurnik-admin`, bridge `vmbr0` and the addresses are
examples, use yours:

```shell
qm create 7050 --name kurnik-appliance --pool kurnik-admin --ostype l26 \
  --cores 4 --memory 6144 --scsihw virtio-scsi-single \
  --scsi0 shared:0,import-from=local:import/kurnik-appliance-<version>.qcow2 \
  --scsi1 shared:40 --boot order=scsi0 --net0 virtio,bridge=vmbr0,firewall=1 \
  --agent 1 --ide2 shared:cloudinit --ipconfig0 ip=192.0.2.10/24,gw=192.0.2.1 \
  --nameserver 192.0.2.53 --sshkeys ~/.ssh/id_ed25519.pub
qm start 7050
```

## 2. Open the wizard

Open the VM's console in Proxmox. Above the login prompt it shows:

- the address of the wizard, `https://<address>/`;
- the SHA-256 fingerprint of its certificate;
- a setup code of six words.

Open the address in your browser. The certificate is self-signed: check
that the browser shows the same fingerprint, then continue. Enter the setup
code.

The console shows until when the code is valid (an hour). The code works
once. After it expires, the next attempt makes a new one on the console.
Wrong codes delay the next try from the same address, by a second at first
and up to about a minute; from behind the same NAT, that is everyone there.

## 3. Connect to Proxmox

The wizard needs an API token with `Administrator` on `/`, for the install
only. It shows the commands to make one that expires in an hour; run them in
a node's shell:

```shell
pveum user add kurnik-setup@pve
pveum acl modify / --users kurnik-setup@pve --roles Administrator
pveum user token add kurnik-setup@pve setup --privsep 0 --expire $(( $(date +%s) + 3600 ))
```

Give the address of a node. The wizard shows the fingerprint of that node's
certificate before it sends the token anywhere:

- If you paste the cluster's CA (`cat /etc/pve/pve-root-ca.pem` on a node),
  the wizard checks the certificate against it.
- Without the CA, compare the fingerprint with the one in Proxmox under the
  node's System, Certificates, and confirm it. The token then goes only to
  that certificate. Over that connection the wizard reads the cluster's CA
  (`pve-root-ca.pem`) and, when the certificate is signed by it for the
  address you gave, the installation verifies Proxmox with that CA. When
  it is not (a certificate of your own, or an address the certificate
  does not name), the wizard says so, and the installation would trust the
  endpoint without checking it (`insecureSkipVerify`): paste the CA that
  signed the certificate instead.

  The installation then trusts only that CA. If you later give Proxmox a
  certificate signed by another CA (your own, or ACME), put that CA into
  the environment first (`sudo kubectl edit proxmoxenvironment <name>`,
  `spec.endpoint.caBundle`; leave it empty for a publicly trusted one), or
  kurnik's controllers lose the connection to Proxmox. An upgrade keeps the
  installed environment: an appliance installed before kurnik read the CA
  stays on `insecureSkipVerify` until you set `caBundle` this way.

Then paste the token as one line: the `full-tokenid` that `pveum` printed,
`=`, and its `value`, for example `kurnik-setup@pve!setup=<value>`. The
wizard refuses a token that lacks Administrator on `/`, and warns about a
token that does not expire. It keeps the token in memory only: never on
disk, never in the cluster.

## 4. Choose what kurnik may use

The wizard reads your cluster and offers its nodes, the storages that hold
VM disks, the SDN zones (use one of type Simple) and a free block of VMIDs.
Choose them, give the name of this Proxmox cluster in kurnik (default
`main`; tenants name it as `environmentName`), the pool of node templates
(default `kurnik-images`) and the DNS servers for the clusters. You may also give the size of managed
monitoring ([Sizing managed monitoring](monitoring-sizing.md)) and an OpenID
Connect issuer for sign-in to clusters. Note the template VMID the wizard
suggests under the range: you need it for the node template (below). The wizard writes the
`ProxmoxEnvironment` and runs `kurnik init` with it. The appliance's address
becomes the address where tenant clusters send their metrics.

If `kurnik init` fails, the wizard shows its output. Fix the cause and run it
again from the wizard: it is safe to repeat.

## 5. Set up backups

The appliance holds every tenant's Proxmox token: back it up every hour, to
a place that survives the appliance. Before this step, on your own computer,
make a key pair with `age-keygen` of [age](https://github.com/FiloSottile/age/releases)
1.4 or newer (1.3 with `-pq`; kurnik takes only `age1pq1...` keys, and
older distribution packages make keys it refuses), and keep the private key
safe, away from the appliance:

```shell
age-keygen -o kurnik-backup.key
age-keygen -y kurnik-backup.key   # the public key, age1pq1...
```

In the wizard, paste the public key (several, one per line, if more than one
administrator should be able to restore) and say where backups go:

- `s3://bucket/prefix`, with the S3 endpoint and an access key that may
  list, write and delete there, and the CA of the store's certificate if it is
  one of your own; or
- a directory on a network share mounted on the appliance (NFS, SMB). The
  image has no NFS or SMB client: install one (`sudo apt-get install
  nfs-common`) and mount the share yourself. That mount is set up on the OS
  disk, so after an upgrade, mount it again before the next hourly backup.
  The wizard refuses a directory on the appliance's own disks. S3 needs
  none of this.

The wizard takes a first backup right away and shows its output; only when
that works does it switch on the hourly backup (the `kurnik-backup.timer`
unit, 48 archives kept unless you choose another number). *Skip* leaves the
appliance without a backup, and the wizard says so; set it up later as
[Backing up and restoring](backup.md#on-the-appliance) describes.

## 6. Delete the token

When kurnik is installed, the wizard tags the appliance VM
`kurnik-appliance` in Proxmox and adds a note to it. It then shows the
commands that delete the token and its user:

```shell
pveum user token remove kurnik-setup@pve setup
pveum user delete kurnik-setup@pve
```

Run them and click *I deleted it, check*. Once Proxmox refuses the token,
the wizard forgets it, deletes the setup code and switches itself off for
good. kurnik's operator works with the narrow platform token that
`kurnik init` made.

<a id="node-template"></a>For the node template, `kurnik image import` on
your workstation takes the appliance's environment file and a token with
`Administrator` on `/` (make one as in step 3, and delete it afterwards). As
`--vmid`, use the template VMID the wizard suggested, outside the range of
cluster VMIDs:

```shell
ssh kurnik@<address> sudo cat /var/lib/kurnik-appliance/environment.yaml > environment.yaml
kurnik image import --environment environment.yaml --token-file token \
  --file ~/images/kube-v1.36.7/ubuntu-2404-kube-v1.36.7 --kubernetes-version v1.36.7 \
  --vmid 1001 --import-storage local
```

To work with the management cluster, sign in with `ssh kurnik@<address>` and
use `sudo kubectl ...` (the kubeconfig is root's). Next: a tenant and a
cluster, as in the [quick start](poc-quickstart.md#a-tenant-and-a-cluster),
with the name you gave in step 4 as the Tenant's `environmentName`.

## Upgrade

A new kurnik version comes as a new appliance image. You replace the VM's
first disk (the OS) with it and keep the second disk, which holds the
management cluster and the appliance's state. The wizard then runs again,
in upgrade mode.

1. Download the new `kurnik-appliance-<version>.qcow2` to the Import storage,
   as in [Create the VM](#1-create-the-vm).
2. Back up the management cluster first:
   `sudo systemctl start kurnik-backup.service`, then check
   `journalctl -u kurnik-backup.service` (see [backup.md](backup.md)). A
   Proxmox backup of the VM taken while it runs is only crash-consistent.
3. Shut the VM down (Shutdown in Proxmox; it can take two minutes while
   the management cluster stops) and replace its OS disk, here VM 7050 on storage
   `shared` (documentation names, use yours):

   ```shell
   qm set 7050 --delete scsi0                    # the old OS disk becomes unusedN
   qm config 7050 | grep ^unused                 # check which N it got, here 0
   qm disk unlink 7050 --idlist unused0 --force  # and delete it
   qm set 7050 --scsi0 shared:0,import-from=local:import/kurnik-appliance-<version>.qcow2 --boot order=scsi0
   qm start 7050
   ```

   A VM made from the OVA has its disks on SATA: write `sata0` in place of
   `scsi0` in all these commands. The new image is still the qcow2.

   Do not touch the data disk, `scsi1` (`sata1` in a VM from the OVA). If backups go to a network share,
   mount it again after the VM is up, as
   [backup.md](backup.md#on-the-appliance) describes: the mount lived on
   the old OS disk, and backups fail until it is back. The same goes for
   anything you kept in `/home/kurnik` or changed outside the management
   cluster: only the data disk is kept, so copy such files off first.
4. The console shows a new setup code. Open the wizard, enter the code and
   connect with a new short-lived administrator token, as for the install.
   The address of Proxmox must be one of the installation's endpoints.
5. Click *Upgrade kurnik*. The wizard runs `kurnik init` of the new version
   with the installation's environment, which keeps everything that exists
   and adds the new class releases; clusters keep theirs. Then delete the
   token as in [step 6](#6-delete-the-token).

The monitoring address, the size of managed monitoring and the OpenID
Connect provider stay as installed. When the versions match, the wizard
does not start: a restart of the appliance shows no setup code. An older
image over a newer installation does not start either: downgrades are not
supported.

## Security

- **The appliance holds every tenant.** Anyone who has one of these can
  reach every tenant's Proxmox tokens: `VM.Console`, `VM.Config.*`,
  `VM.Backup` or, with the guest agent on, `VM.GuestAgent.*` (file read and
  write, commands as root) on the appliance VM; `Sys.Modify` on `/` (the
  QEMU monitor); read access to its backups; `Sys.Console` or root on a
  node that holds its disks. Keep it in an
  administrators-only pool, and encrypt its backups.
- **Back up the management cluster off the appliance** (step 5). A Proxmox
  backup of the VM is only crash-consistent; see
  [Backing up and restoring the management cluster](backup.md).
- **Who can read the setup code.** Anyone with `VM.Console` on the
  appliance VM (directly or through its pool), with
  `VM.GuestAgent.FileRead` or more (it is in a file on the appliance), and
  any local user of the appliance (the banner file). The appliance has no
  local users other than the administrator's. That is why the VM goes into
  the administrators-only pool before its first start. The code works once
  and for an hour, and it is deleted when the wizard switches itself off.
  Until then, whoever reads a new code on the console can take over the
  wizard, including the connection made with your token.
- **What the appliance exposes.** The management cluster's API listens on
  the appliance itself only (127.0.0.1); administrators reach it with SSH.
  On the network:

  | Port | Open | For whom |
  | --- | --- | --- |
  | 443 (TCP) | until the wizard switches itself off; again in upgrade mode | administrators: the wizard |
  | 22 (TCP) | always; sign-in only with the SSH key given in cloud-init or the console dialog | administrators |
  | 30443 (TCP) | always, once kurnik is installed | tenant cluster VMs: metrics to managed monitoring |
  | 30444 (TCP) | once you [install the web console](console.md) | the browsers of tenants' owners |

  The appliance itself connects to the Proxmox API (8006), to the API
  servers of tenant clusters on the tenant networks, to your backup target,
  and to the internet over HTTPS (install, upgrades, security updates).
  Nothing needs to reach it except the ports above.
- **Firewall.** The appliance has no firewall of its own. Use the Proxmox VM
  firewall: tick *Firewall* on its network device and allow only the ports
  above, here administrators on 192.0.2.0/24 and one tenant network
  198.51.100.0/24 (documentation ranges, use yours), in
  `/etc/pve/firewall/7050.fw`:

  ```text
  [OPTIONS]
  enable: 1
  dhcp: 1
  policy_in: DROP

  [RULES]
  IN ACCEPT -source 192.0.2.0/24 -p tcp -dport 443
  IN ACCEPT -source 192.0.2.0/24 -p tcp -dport 22
  IN ACCEPT -source 198.51.100.0/24 -p tcp -dport 30443
  ```

  Add a line for port 30443 for each tenant network. `dhcp: 1` lets DHCP
  through when the appliance gets its address that way. With the web console,
  add one for port 30444 from the networks of the people who use it.
