# S3a: CAPMOX keeps tenants' credentials apart

Issue #5. Team 2 with team 3. **Run first.** The tenant model rests on it: a
failure stops P0 with a proposal to the product owner.

## Question

Can one CAPMOX controller manage clusters of several tenants, each with its
own Proxmox token, without ever using one tenant's token, or its own, for
another tenant?

## Needs

- A management cluster (kind is enough) with Cluster API core, the kubeadm
  providers, the in-cluster IPAM provider and CAPMOX v0.9, in the versions
  CAPMOX is built against.
- A node image template readable by both tenants.
- Two namespaces, `tenant-team-a` and `tenant-team-b`.
- On Proxmox, for each tenant: a pool, a VMID range and a user with one
  token that has rights on its own pool only, as in the
  privileges contract (`contracts/proxmox-privileges.md`), section 3.1
  (present on its own branch until merged).
- **The controller's own credentials must be a token that can do nothing**
  (a user without any ACL). Criterion 4 depends on it.

## Steps

1. Create pools, users and tokens. For each tenant:

   ```shell
   pveum pool add spike-s3a-team-a
   pveum user add spike-s3a-team-a@pve
   pveum user token add spike-s3a-team-a@pve capmox --privsep 1
   ```

   Then set the ACLs of section 3.1 of the privileges contract for the user
   and for the token. Note the token secrets; they are shown once.
2. In each namespace create a Secret with that tenant's token, in the form
   CAPMOX documents for `credentialsRef`.
3. Write one ClusterClass whose `ProxmoxClusterTemplate` sets
   `credentialsRef` **with a name and without a namespace**. Create it once
   in a third namespace and reference it from both tenants' clusters.
4. Create one cluster per tenant from that class **at the same moment**
   (one `kubectl apply` with both), one control-plane node and one worker
   each, VMIDs from the tenant's range.
5. While both are being created, scale both worker pools to three, then
   back to one.
6. On Proxmox, read the task log per user (`pvesh get /cluster/tasks`,
   filtered by user) and the pool membership of every VM.
7. Rotate team-a's token: create a second token, write it into the Secret,
   delete the first on Proxmox. Scale team-a's workers by one.
8. Break team-b's Secret three ways, one after another, each followed by a
   scale-up and a look at the conditions and at the task log: wrong secret
   value; Secret deleted; `credentialsRef` pointing at a name that does not
   exist.
9. Create a third cluster in `tenant-team-b` whose `ProxmoxCluster` names
   team-a's Secret **with** `namespace: tenant-team-a` (written by hand,
   not through the class).
10. Delete both clusters at the same moment. Clean up.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | Both clusters are created, scaled and deleted at the same time; every task on Proxmox for a VM of team-a was run by team-a's token and likewise for team-b; no task was run by the controller's own token |
| 2 | With `credentialsRef` set by the class without a namespace, each cluster uses the Secret of its own namespace |
| 3 | After step 7 the scale-up succeeds with no restart of CAPMOX and no recreation of the cluster; record how long it took |
| 4 | In each case of step 8 the machine does not appear, the `ProxmoxCluster` or `ProxmoxMachine` shows a condition that names the cause, and no task on Proxmox was run by any other token |

## Also record

- Step 9: does it work? It is expected to (the field allows a namespace).
  This is the cross-tenant risk the admission rules must close; write down
  exactly which fields a tenant would have to control.
- Whether CAPMOX caches clients per cluster or per Secret, and for how long.
- Whether two clusters drawing VMIDs from two ranges at once ever collide.
- What a tenant sees in events and conditions when its token is refused.

## If it fails

Stop P0. Write the proposal: what CAPMOX would need (an upstream change, a
controller per tenant, or another provider), with effort, and take it to the
product owner.
