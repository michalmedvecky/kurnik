# Proposal 0010: where a tenant's alerts are sent

Status: **accepted** on 2026-12-28 (option B, questions 1 and 2 of section 7), recorded as
[decision 0047](../decisions/0047-tenants-choose-alert-receivers.md), which has what changed while
it was designed further. Question 3 is
decided too: yes, after 0.2 (2026-12-29).

Date: 2026-12-28. Release 0.2, spec section 13a.

## 1. Summary

Managed monitoring raises alerts, and with #276 the console shows them. Nobody
gets one who does not look: kurnik sends alerts nowhere, and a tenant has no
way to say where they should go. The specification promises that tenants
"choose where notifications go".

**Recommendation:** a small object, `AlertReceiver`, in the tenant's namespace.
Its owner writes e-mail addresses or the https address of a webhook into it, in
the console or with `kubectl`. The platform administrator names the mail server
once for the whole installation. Webhooks reach only the internet unless the
administrator allows a network.

## 2. What is there

- Mimir runs an Alertmanager with a configuration per tenant. Every tenant has
  the empty fallback, so alerts end there.
- Neither the gateway nor the read API has a path that writes that
  configuration for a person. The monitoring contract says that alerts reach a
  receiver "once the tenant configures its Alertmanager"; a tenant cannot.
- Tenant owners cannot create or read Secrets in their namespace.

## 3. The risk to design for

The Alertmanager sends from the management host. Whoever chooses the address
makes that host open a connection to it, and the host reaches what tenants must
not: the Proxmox API, the object store, the site's own network.

Mimir 3.2.7 can block private networks for receivers
(`alertmanager_receivers_firewall_block_private_addresses` and
`..._block_cidr_networks`). It checks the address after the name is resolved,
so a name that points inside does not get around it. **E-mail does not pass
through this check** (`buildReceiverIntegrations` in Mimir's
`pkg/alertmanager/alertmanager.go` gives the dialer to the HTTP integrations
only). A tenant that may name a mail server could therefore reach any address
and port.

From the source; not tried on a running Mimir yet.

## 4. Options

**A. Tenants write the Alertmanager's own configuration** through a new write
path. All of Alertmanager's features, no new object. But it lets a tenant name
a mail server (section 3), so kurnik would have to parse and filter the
configuration, now and after each Mimir release. And it is no form for someone
who has never used `kubectl`.

**B. An object `AlertReceiver` (recommended).** The operator writes the
Alertmanager's configuration from it; the tenant chooses only a destination.

**C. The administrator sets receivers in the `Tenant`.** Least work and no new
right for tenants, but every change of an address goes through the
administrator, and the specification says that tenants choose.

## 5. Option B in detail

```yaml
apiVersion: kurnik.run/v1alpha1
kind: AlertReceiver
metadata: { name: on-call, namespace: tenant-team-a }
spec:
  minSeverity: warning          # or critical; warning is the default
  email:
    to: [ops@example.com]
  # or, one of the two:
  # webhook: { url: "https://hooks.example.com/services/...", format: slack }   # or json
status:
  conditions: [ { type: Ready, status: "True" } ]
```

- **Rights.** Tenant owners create, change, read and delete `AlertReceiver`s in
  their namespace, at most 10. This is a new right for tenants.
- **Mail server.** `kurnik init --alert-smtp-*` (host, sender, user, password
  file). The operator writes it into each tenant's Alertmanager configuration in
  Mimir, which no tenant can read. Without it an e-mail receiver is refused,
  and the message says whom to ask.
- **Webhooks.** https only. Mimir blocks private, loopback and link-local
  addresses, plus the networks of the installation it knows of (management
  host, Proxmox, tenant networks), as those may be public addresses. An
  administrator allows a site's own chat server with `--alert-webhook-allow
  CIDR`. Mimir has only block lists, so the operator computes them.
- **A webhook's address is often its password.** It is in the object's `spec`,
  where the tenant's owners and the platform's administrators can read it, and
  in the backup of the management cluster.
- **Flood.** Per tenant at most one notification in 10 seconds on average
  (`alertmanager_notification_rate_limit`), and alerts are grouped by cluster
  and rule. Resolved alerts are sent too.
- **Is it working?** The console has a button that sends a test alert. How a
  failed delivery gets into the object's conditions is to be worked out: Mimir
  counts failures per tenant and kind of receiver, not per receiver.
- **Console.** A section on the tenant's page: list, add, test, delete, with a
  dry run first, as everywhere.

A tenant's **own alert rules** are the other half of the sentence in the
specification. They need PromQL, so the person of 0.2's gate would not write
them. Recommended: not in 0.2, but in a later release as a second object.

## 6. How it is proven

- On kind (`test/monitoring/kind.sh`): a webhook receives an alert and its end;
  addresses of the management network, a name that resolves to one, and a
  redirect to one are refused; one tenant's receiver never gets another's
  alert; a mail arrives through the installation's server.
- On nested Proxmox: an owner adds a receiver in the console, and an alert on a
  real cluster arrives.

## 7. Questions for the product owner

1. May tenants choose destinations themselves, which makes the management host
   connect to addresses they name, within the limits above? (Recommended: yes,
   option B.)
2. Webhooks to the internet by default, private networks only when the
   administrator allows them? (Recommended: yes.)
3. A tenant's own alert rules after 0.2? (Recommended: yes; the specification
   gets a sentence.)

## 8. Effort

One new kind with its webhook, the operator's part, the options of
`kurnik init`, the console's section and the tests: about four pull requests.
