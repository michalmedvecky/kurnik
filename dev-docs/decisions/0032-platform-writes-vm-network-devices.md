# 0032 The platform writes tenant VMs' network devices; CAPMOX's token cannot touch the firewall

Status: accepted by the product owner on 2026-12-17 ("treat it as a defect to fix"); the design
below is the implementation, to be approved by the leads of teams 1, 2 and 3.

## Context

The lab run of the privilege checks (PR 58) showed that a tenant's `capmox` token switches off the
firewall of its tenant's VMs. Proxmox guards a VM's network devices and also its firewall options,
rules and ipsets with one privilege, `VM.Config.Network` (`pve-firewall`,
`rules_modify_permissions`); the token held it through `PVEVMAdmin`, because CAPMOX writes the
network device of every clone. Proxmox has no separate firewall privilege.

## Decision

- The `capmox` token holds `kurnik-<ID>-capmox-vm` on the tenant's pool: the privileges of
  `PVEVMAdmin` without `VM.Config.Network`, and without `VM.Snapshot`, `VM.Snapshot.Rollback` and
  `VM.Backup`, which CAPMOX does not use and which could bring back an older network device (a
  rollback restores `net*` with no privilege check; a restore over a VM checks only `SDN.Use`).
- The tenant operator writes every tenant VM's network device right after CAPMOX clones it, with
  the platform token: the device the `ProxmoxMachine` names, `net0` only, on the tenant's own
  bridge, with the firewall flag on, in the form CAPMOX compares (model, bridge, MTU, VLAN,
  queues, and the firewall flag with patch 0002). CAPMOX then finds the device in place and writes
  none. Until the operator has written it, CAPMOX's first configuration call is refused and
  retried; the VM is not started before that.
- A machine that names another bridge, another device, the firewall off, or a bridge name CAPMOX
  cannot read (letters, digits and `_` only) gets a `FirewallFailed` event, and kurnik writes
  neither its device nor its firewall.
- A device change that stays pending (a running VM) leaves the VM closed until it applies.

## Consequences

- The privilege checks fail if any tenant token holds `VM.Config.Network`, or if `capmox` changes
  its VM's firewall or attaches a VM to any bridge (contract, N4 and N10b).
- The cluster classes (team 1) keep exactly one device, `net0`, on the tenant's bridge, with
  `firewall: true`.
- Patch 0002 (the firewall flag in CAPMOX) is no longer needed for isolation: CAPMOX writes no
  device. It stays until its upstream pull request is decided (0007), since it makes CAPMOX's
  comparison include the flag.
- Each new node takes a few seconds longer: CAPMOX retries its first configuration.
- With decision 0030 the platform role holds `VM.Config.Network` on tenant VMs (all of
  `PVEVMAdmin`), so it can delegate the new role.
