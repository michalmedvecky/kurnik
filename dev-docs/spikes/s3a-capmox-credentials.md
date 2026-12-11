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
- The node image template (README), readable by both tenants.
- Two namespaces, `tenant-team-a` and `tenant-team-b`.
- On Proxmox, for each tenant: a pool, a VMID range and a user with one
  token that has rights on its own pool only, as in the
  privileges contract (`contracts/proxmox-privileges.md`), section 3.1
  (present on its own branch until merged).
- **The controller's own credentials** (`PROXMOX_TOKEN` and
  `PROXMOX_SECRET` at `clusterctl init`) **are a canary**: a token of its
  own user `spike-s3a-canary@pve` with full rights on both tenants' pools.
  If CAPMOX ever falls back to it, the action succeeds and the logs name
  that user. A token without rights would be refused silently and a
  fallback could not be told from none. Step 11 repeats the failures with a
  token without any ACL, which is what kurnik will run with.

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
4. Create **two clusters for team-a and one for team-b** from that class
   at the same moment (one `kubectl apply`), one control-plane node and one
   worker each. Team-a's two clusters share the tenant's Secret, VMID range
   and `InClusterIPPool`.
5. While they are being created, scale all worker pools to three, then
   back to one.
6. On every Proxmox node read the API proxy's request log and the task
   list per user (README, "Evidence"), and the pool membership of every
   VM.
7. Rotate team-a's token: create a second token, write it into the Secret,
   delete the first on Proxmox. Scale team-a's workers by one. Then call
   the API with the deleted token and expect `401`.
8. Break team-b's Secret three ways, one after another, each followed by a
   scale-up and a look at the conditions and at the task log: wrong secret
   value; Secret deleted; `credentialsRef` pointing at a name that does not
   exist.
9. Create a third cluster in `tenant-team-b` whose `ProxmoxCluster` names
   team-a's Secret **with** `namespace: tenant-team-a` (written by hand,
   not through the class).
10. Delete one of team-a's clusters and look at the tenant's Secret: its
    owner references and finalizers, and whether it is still there. Then
    delete the other two at the same moment.
11. Reinstall CAPMOX with a controller token that has no ACL at all and
    repeat step 8 once, to see the conditions kurnik's users would see.
12. Clean up (README, rule 4).

## Criteria

| # | Passed when |
| --- | --- |
| 1 | The clusters of both tenants are created, scaled and deleted at the same time; in the request logs every request about team-a's pool or VMs carries team-a's token and likewise for team-b; the canary user appears in no request about either pool |
| 2 | With `credentialsRef` set by the class without a namespace, each cluster uses the Secret of its own namespace |
| 3 | After step 7 the scale-up succeeds without recreating the cluster. Record whether CAPMOX had to be restarted and how long it took: a restart does not fail the criterion, but the privileges contract, section 6, has to plan for it |
| 4 | In each case of step 8 the machine does not appear, the `ProxmoxCluster` or `ProxmoxMachine` shows a condition that names the cause, and the request logs show no request by the canary or by the other tenant's token |
| 5 (added) | Two clusters of one tenant on one Secret, one VMID range and one address pool do not collide, and deleting one leaves the other and the Secret working (API contract, open points; class contract, open point 5) |

## Also record

- Step 9: does it work? It is expected to (the field allows a namespace).
  This is the cross-tenant risk the admission rules must close; write down
  exactly which fields a tenant would have to control.
- Whether CAPMOX caches clients per cluster or per Secret, and for how long.
- Whether CAPMOX puts an owner reference or a finalizer on the Secret, and
  what that means for a Secret shared by a tenant's clusters and for the
  "Secret deleted" case of step 8.
- Lines N11 and N14 of the privileges contract (step 7, step 11).
- What a tenant sees in events and conditions when its token is refused.

## If it fails

Stop P0. Write the proposal: what CAPMOX would need (an upstream change, a
controller per tenant, or another provider), with effort, and take it to the
product owner.
