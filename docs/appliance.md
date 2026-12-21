# Install with the appliance

The kurnik appliance is a VM image that holds everything kurnik needs. You
import it into Proxmox VE, start it, and finish the install in a web wizard
in your browser. You need no workstation tools and no environment file.

The appliance runs kurnik's management cluster. That cluster holds every
tenant's Proxmox tokens, so treat the appliance VM like a Proxmox
administrator account (see [Security](#security)).

Nothing is released yet. Until it is, build the image as
[`appliance/README.md`](../appliance/README.md) describes.

## What you need

On Proxmox VE 9.2 or later, everything the [quick start](poc-quickstart.md)
lists under "What you need" (free VMIDs, an SDN zone, a shared storage, the
datacenter firewall on), and also:

- a storage with the content type Import (Datacenter, Storage, Content), to
  upload the image to;
- an address for the appliance on a network that reaches the Proxmox API
  (port 8006) and the tenant networks. DHCP works. Without it, give the
  address in a cloud-init drive (below), or set it on the VM console:
  without DHCP or a cloud-init drive, the console (tty1) asks for an
  address, gateway, DNS and optionally an SSH key about a minute after
  boot. The appliance keeps them on its data disk, so they survive an
  upgrade. `sudo kurnik-appliance-network` opens the dialog again, and
  `sudo kurnik-appliance-network --reset` hands the network back to
  cloud-init;
- a pool that only Proxmox administrators may see, for the appliance VM.

## 1. Create the VM

1. Datacenter, Storage, the Import storage, *Download from URL*: paste the
   URL of `kurnik-appliance-<version>.qcow2`, pick SHA-256 under Checksum
   and paste the value from the release page.
2. *Create VM*, with these settings:
   - **General:** a VMID outside the range kurnik will use, and the
     administrators-only pool. Put it in that pool **before the first
     start**: whoever can open the VM's console can install kurnik.
   - **OS:** Do not use any media.
   - **System:** SCSI controller *VirtIO SCSI single*; tick *Qemu Agent*.
   - **Disks:** delete the proposed disk. Add the first disk with *Import*
     from the Import storage, the uploaded qcow2. Add a second, empty disk of
     40 GiB. The appliance keeps all its state on the second disk.
   - **CPU and memory:** 4 cores, 6 GiB.
   - **Network:** *VirtIO*, on the bridge chosen above.
3. Without DHCP: Hardware, Add, *CloudInit Drive*. Then under Cloud-Init,
   set IP Config (address/prefix and gateway), DNS and, if you want SSH
   access, your public SSH key.
4. Start the VM.

The same from a node's shell (documentation addresses, use yours):

```shell
qm create 7050 --name kurnik-appliance --pool kurnik-admin --ostype l26 \
  --cores 4 --memory 6144 --scsihw virtio-scsi-single \
  --scsi0 shared:0,import-from=local:import/kurnik-appliance-v0.2.0.qcow2 \
  --scsi1 shared:40 --boot order=scsi0 --net0 virtio,bridge=vmbr0 --agent 1 \
  --ide2 shared:cloudinit --ipconfig0 ip=192.0.2.10/24,gw=192.0.2.1 \
  --nameserver 192.0.2.53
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

The code works once and for an hour. After that, or after five wrong tries,
the console shows a new one. Wrong codes slow sign-in down.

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
  that certificate. The installation trusts the endpoint without a CA
  (`insecureSkipVerify`), as an installation without a CA does today.

Then paste the token, one line `kurnik-setup@pve!setup=<secret>`. The
wizard refuses a token that lacks Administrator on `/`, and warns about a
token that does not expire. It keeps the token in memory only: never on
disk, never in the cluster.

## 4. Choose what kurnik may use

The wizard reads your cluster and offers its nodes, the storages that hold
VM disks, the SDN zones and a free block of VMIDs. Choose them, and give the
DNS servers for the clusters. You may also give the size of managed
monitoring ([Sizing managed monitoring](monitoring-sizing.md)) and an OpenID
Connect issuer for sign-in to clusters. The wizard writes the
`ProxmoxEnvironment` and runs `kurnik init` with it. The appliance's address
becomes the address where tenant clusters send their metrics.

If `kurnik init` fails, the wizard shows its output. Fix the cause and run it
again from the wizard: it is safe to repeat.

## 5. Set up backups

The appliance holds every tenant's Proxmox token: back it up every hour, to
a place that survives the appliance. Before this step, on your own computer,
make a key pair with `age-keygen` of [age](https://github.com/FiloSottile/age/releases)
1.4 or newer, and keep the private key safe, away from the appliance:

```shell
age-keygen -o kurnik-backup.key
age-keygen -y kurnik-backup.key   # the public key, age1pq1...
```

In the wizard, paste the public key (several, one per line, if more than one
administrator should be able to restore) and say where backups go:

- `s3://bucket/prefix`, with the S3 endpoint and an access key that may
  list, write and delete there; or
- a directory on a network share mounted on the appliance (NFS, SMB). The
  wizard refuses a directory on the appliance's own disks.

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

Next: a tenant and a cluster, as in the
[quick start](poc-quickstart.md#a-tenant-and-a-cluster).

## Upgrade

A new kurnik version comes as a new appliance image. You replace the VM's
first disk (the OS) with it and keep the second disk, which holds the
management cluster and the appliance's state. The wizard then runs again,
in upgrade mode.

1. Download the new `kurnik-appliance-<version>.qcow2` to the Import storage,
   as in [Create the VM](#1-create-the-vm).
2. Back up the management cluster first. A backup of the VM taken while it
   runs is only crash-consistent.
3. Shut the VM down (Shutdown in Proxmox; it can take two minutes while
   the management cluster stops) and replace its OS disk, here VM 7050 on storage
   `shared` (documentation names, use yours):

   ```shell
   qm set 7050 --delete scsi0                    # the old OS disk becomes unusedN
   qm config 7050 | grep ^unused                 # check which N it got, here 0
   qm disk unlink 7050 --idlist unused0 --force  # and delete it
   qm set 7050 --scsi0 shared:0,import-from=local:import/kurnik-appliance-v0.3.0.qcow2 --boot order=scsi0
   qm start 7050
   ```

   Do not touch `scsi1`, the data disk.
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

- **The appliance holds every tenant.** Whoever has `VM.Console`,
  `VM.Monitor`, `VM.Config.*`, `VM.Backup` or, with the guest agent on,
  `VM.GuestAgent.*` (file read and write, commands as root) on the
  appliance VM, can read its backups, or has `Sys.Console` or root on a
  node that holds its disk, can reach every tenant's Proxmox tokens. Keep it in an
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
- **What the appliance exposes.** The management cluster's API listens on
  the appliance itself only (127.0.0.1); administrators reach it with SSH.
  On the network:

  | Port | Open | For whom |
  | --- | --- | --- |
  | 443 (TCP) | until the wizard switches itself off; again in upgrade mode | administrators: the wizard |
  | 22 (TCP) | always; sign-in only with the SSH key given in cloud-init or the console dialog | administrators |
  | 30443 (TCP) | always, once kurnik is installed | tenant cluster VMs: metrics to managed monitoring |

  The appliance itself connects to the Proxmox API (8006) and to the API
  servers of tenant clusters on the tenant networks. Nothing else needs to
  reach it.
- **Firewall.** The appliance has no firewall of its own. Use the Proxmox VM
  firewall: tick *Firewall* on its network device and allow only the ports
  above, here administrators on 192.0.2.0/24 and one tenant network
  198.51.100.0/24 (documentation ranges, use yours), in
  `/etc/pve/firewall/7050.fw`:

  ```text
  [OPTIONS]
  enable: 1
  policy_in: DROP

  [RULES]
  IN ACCEPT -source 192.0.2.0/24 -p tcp -dport 443
  IN ACCEPT -source 192.0.2.0/24 -p tcp -dport 22
  IN ACCEPT -source 198.51.100.0/24 -p tcp -dport 30443
  ```

  Add a line for port 30443 for each tenant network.
