# Backing up and restoring the management cluster

The management cluster holds every tenant, every cluster's Cluster API
objects and every Proxmox token kurnik uses. If it is lost, workload clusters
keep running, but nothing can be created, scaled, repaired or deleted until it
is back. `kurnik backup` saves it; `kurnik restore` makes it again.

Tenant clusters have [backups of their own](cluster-backup.md).

This page is for the management cluster that `kurnik init` makes in kind (on
the kurnik appliance or on your own host). How it works and why is in
[decision 0034](../dev-docs/decisions/0034-management-cluster-backup.md).

## What a backup holds

One file, `kurnik-backup-<installation>-<time>.tar.gz.age`, with:

- an etcd snapshot: every object of the management cluster, Secrets included;
- the cluster's certificate authorities and service account key, so that a
  restored cluster accepts the certificates and tokens the old one issued;
- a list of the kurnik and Cluster API objects with their UIDs, which restore
  checks.

With hosted clusters it also holds a snapshot of each one's etcd. If one of
them cannot be read, `kurnik backup` saves the archive, deletes no old one and
fails, naming the cluster.

It does **not** hold other volumes inside the management cluster. After a restore
managed monitoring starts again with the platform's default alerts, and:

- with the bundled object store, everything it kept is gone: the metrics so far,
  the alert rules and Alertmanager configurations tenants made themselves, and
  the [backups of the tenants' clusters](cluster-backup.md);
- with a site's own S3 store, only what was not uploaded there yet is gone:
  about the last three hours of metrics.

**The file is as sensitive as the management cluster**: with it and the key,
anyone has every tenant's Proxmox token. It is always encrypted with
[age](https://age-encryption.org); there is no unencrypted mode.

## Before the first backup

1. **Make a key pair away from the management cluster**, on an administrator's
   workstation, with `age-keygen` of [age](https://github.com/FiloSottile/age/releases)
   1.4 or newer (1.3 with `-pq`). kurnik takes only post-quantum keys
   (`age1pq1...`), the default since 1.4; older distribution packages make
   classic keys, which kurnik refuses.

   ```sh
   age-keygen -o kurnik-backup.key
   age-keygen -y kurnik-backup.key > kurnik-backup.pub
   ```

   Keep `kurnik-backup.key` where your other recovery secrets are (a password
   manager or a safe). Only `kurnik-backup.pub` goes to the management
   cluster's host. Lose the private key and the backups cannot be restored.
   The public file may list several keys, one per line, for example one per
   administrator.

2. **Choose where backups go, off this host.** A directory on the same VM
   does not survive the VM. Either:
   - an S3 bucket: a dedicated bucket or prefix, with an access key that may
     list, write and delete there. Put the key in a file, one line
     `access-key:secret-key`, mode 0600;
   - a directory on a mounted network share (NFS, SMB).

   Whoever can write there can plant an archive: age proves who can read a
   file, not who wrote it, and the public key is on the host. Let only this
   host write there (object lock or versioning on the bucket helps), and
   check the SHA-256 that restore prints against the one in your backup logs
   (`sha256sum` of the archive).

## Taking a backup

```sh
kurnik backup --to s3://kurnik-backups/prod \
  --s3-endpoint s3.example.org --s3-credentials-file /etc/kurnik/backup-s3 \
  --recipients-file /etc/kurnik/backup.pub --keep 48
```

or, to a mounted share:

```sh
kurnik backup --to /mnt/backups/kurnik --recipients-file /etc/kurnik/backup.pub --keep 48
```

`--keep N` deletes the oldest archives of this installation there beyond N.
If a CA of your own signed the store's certificate, add
`--s3-ca-file site-ca.pem`, here and to `kurnik restore`. `kurnik backup -h`
lists every option.

Back up **often**, at least hourly: a restore brings the management cluster
back to the moment of the backup, and Proxmox moves on in the meantime (see
"After a restore"). On the appliance this is built in (next section). On another host with
systemd:

```ini
# /etc/systemd/system/kurnik-backup.service
[Unit]
Description=kurnik backup of the management cluster
After=docker.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/kurnik backup --to s3://kurnik-backups/prod \
  --s3-endpoint s3.example.org --s3-credentials-file /etc/kurnik/backup-s3 \
  --recipients-file /etc/kurnik/backup.pub --keep 48
```

```ini
# /etc/systemd/system/kurnik-backup.timer
[Unit]
Description=Hourly kurnik backup

[Timer]
OnCalendar=hourly
RandomizedDelaySec=5m
Persistent=true

[Install]
WantedBy=timers.target
```

```sh
systemctl enable --now kurnik-backup.timer
journalctl -u kurnik-backup.service   # each run's output
```

The service runs as root; it needs `docker`, `kind` and `kubectl` on its path
and the kubeconfig of the management cluster (`kind export kubeconfig --name
kurnik` once, as the same user).

### On the appliance

The appliance runs `kurnik backup` every hour by itself, once its
configuration exists: the setup wizard writes it (step 5 of
[Install with the appliance](appliance.md)). To set it up or change it later,
as root on the appliance, put these files in
`/var/lib/kurnik-appliance/backup/` (on the data disk, so they survive a new
OS disk), each mode 0600:

- `recipients.txt`: the public keys, one per line;
- `s3-credentials` for an S3 location: one line `access-key:secret-key`;
- `s3-ca.crt`, only if a CA of your own signed the store's certificate: that CA
  in PEM. Name it in the `"s3"` block: `"caFile":
  "/var/lib/kurnik-appliance/backup/s3-ca.crt"`;
- `config.json`:

  ```json
  {
    "to": "s3://kurnik-backups/appliance",
    "keep": 48,
    "recipientsFile": "/var/lib/kurnik-appliance/backup/recipients.txt",
    "s3": {
      "endpoint": "s3.example.org",
      "credentialsFile": "/var/lib/kurnik-appliance/backup/s3-credentials"
    }
  }
  ```

  An `s3://` location needs the `"s3"` block; for a mounted share, give its
  directory as `"to"` and leave out `"s3"`. A directory given this way
  must be on a network share every time: when the share is not mounted
  (after an upgrade replaced the OS disk, or a failed mount), the backup
  fails and says so instead of writing to the appliance's own disk.

  The image has no NFS or SMB client. Install one and mount the share, for
  example for NFS (documentation address, use yours):

  ```shell
  sudo apt-get install nfs-common
  echo '192.0.2.30:/backups /mnt/backups nfs defaults,_netdev 0 0' | sudo tee -a /etc/fstab
  sudo mkdir -p /mnt/backups && sudo mount /mnt/backups
  ```

  The client and the fstab line live on the OS disk, which an upgrade
  replaces: after every upgrade, do this again before the next hourly
  backup. S3 needs none of it.

Then try it once with `systemctl start kurnik-backup.service` and read
`journalctl -u kurnik-backup.service`. The timer, `kurnik-backup.timer`,
is on in every appliance; without `config.json` the service does nothing.
`kurnik backup --config FILE` takes the same file anywhere; options on the
command line win over it. A directory in the file must be on a network
share on every host; `--to` on the command line is not checked, so a copy
to a local or USB disk is still possible that way.

### Proxmox backups

A Proxmox backup (vzdump or Proxmox Backup Server) of the appliance VM is a
useful extra, not a replacement: it is only crash-consistent. If you take one,
encrypt it (client-side encryption on Proxmox Backup Server) and limit who can
read it, for the same reason as above.

## Restoring

Restore makes a **new** kind cluster from a backup. Use the same kurnik
version that took the backup (it refuses another one), on a host that reaches
the Proxmox API and the tenant networks as the old one did: a new appliance VM
with the old one's address is the simplest.

1. **Make sure the old management cluster is off for good**: its VM stopped
   (and kept stopped, also by Proxmox HA), or its kind cluster deleted. Two
   management clusters would fight over the same Proxmox objects.
2. Copy the private key to the host for the restore, and run:

   ```sh
   kurnik restore --from s3://kurnik-backups/prod/ \
     --s3-endpoint s3.example.org --s3-credentials-file /etc/kurnik/backup-s3 \
     --identity kurnik-backup.key --yes
   ```

   `--from` takes an archive (`s3://.../kurnik-backup-....tar.gz.age` or a
   file), or a directory or `s3://` prefix ending in `/`, from which it takes
   the newest archive. Without `--yes` it only shows the archive and the checks
   above.
3. Delete the private key from the host again.

Restore prints each step and the archive's SHA-256. It creates the kind
cluster `kurnik` (the backed-up name) with the backed-up certificate
authorities, which it keeps in `~/.kurnik/kurnik/pki` (or `--pki-dir`):
**keep that directory** as long as the cluster runs, it is the cluster's CA.
The cluster writes its own certificates there too, owned by root, so removing
it needs `sudo`. It then restores the etcd snapshot,
waits until every pod that ran at backup time runs again (it warns about
those that do not) and checks that every kurnik and Cluster API
object is back with its UID. Images that the local Docker has are loaded into
the new cluster, so an appliance restores without network access to
registries.

### Adding hosted control planes

[Hosted control planes](hosted.md) need ports 30000 to 30039 of the management
host, which `kurnik init --hosted` publishes. A kind cluster made
without those ports cannot get them later, so make it again:

1. Take a backup (`kurnik backup`) and check that it is where you expect it.
2. Delete the kind cluster: `kind delete cluster --name kurnik`. Running
   clusters keep running. Volumes inside the management cluster, such as the
   history of the bundled monitoring store, are lost.
3. Restore as above, with `--hosted` added to `kurnik restore`. If the old
   cluster was itself restored, give a new, empty `--pki-dir`.
4. Run `kurnik init` again with your usual options and `--hosted`.

## After a restore

- Check: `kubectl get tenants,clusters -A`, and the conditions of tenants
  that changed recently.
- **Proxmox may have moved on since the backup.** VMs created after it are not
  known to the restored cluster; look for `kurnik-*` VMs without a `Machine`
  and delete them. A tenant whose Proxmox token was rotated after the backup
  has a token that Proxmox already deleted; the operator notices and makes a
  new one by itself. If you replaced the platform's own token after the backup
  (`kurnik init --new-platform-token`), run `kurnik init` again with your usual
  options first.
- **Backups of clusters made after the backup** look like those of deleted
  clusters: kurnik deletes them a week after the restore, and those of a
  tenant it does not know a week after they were taken. If you need one, copy
  it from the store before that. A tenant whose
  [key is missing](cluster-backup.md#when-the-key-is-missing) gets no new
  backups until you decide what to do with the old ones.
- Take a new backup.
- The API server has a new port on this host: `kind export kubeconfig --name
  kurnik` writes the new address. Administrators' credentials stay valid,
  since the cluster keeps its certificate authority; update the server
  address in copies of the kubeconfig.
- If restore stops halfway, it says what to delete before trying again
  (`kind delete cluster --name kurnik` and the CA directory).
