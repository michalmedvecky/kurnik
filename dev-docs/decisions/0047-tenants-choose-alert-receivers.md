# 0047 Tenants choose where their alerts are sent

Status: accepted. Decided by the product owner on 2026-12-28, as recommended in
[proposal 0010](../proposals/0010-where-alerts-go.md), option B.

## Context

The specification (section 13a) says that tenants choose where notifications go. Managed monitoring raises
alerts, but sends them nowhere. The Alertmanager sends from the management host, which reaches networks that
tenants must not, so an address chosen by a tenant is a risk (proposal, section 3).

## Decision

- A new kind `AlertReceiver` in the tenant's namespace names one destination: e-mail addresses, or the https
  address of a webhook. The tenant's owners create, change and delete it; at most 10 per tenant.
- Mail goes only through the installation's own mail server, which the administrator sets. A tenant never
  names a mail server: Mimir's address check does not cover mail.
- Webhooks reach only public addresses. The administrator can allow networks. The addresses of Proxmox, of
  the management cluster and of tenants stay blocked even inside an allowed network.
- The operator alone writes a tenant's Alertmanager configuration. The monitoring gateway no longer has a
  path to it, for any credential: it holds the mail server's password, and a configuration written by a
  tenant could name a mail server.
- One notification carries all of a tenant's firing alerts, at most one in 5 minutes for each receiver, and the
  same alerts again after 12 hours. The proposal had grouped by cluster and rule with a limit on the rate:
  Mimir drops what is over such a limit until the next interval, so alerts that fire together would arrive
  one by one, 5 minutes apart.

## Consequences

- A tenant makes the management host connect to public addresses it names, and send mail to addresses it
  names, in the name of the installation. The limits above are per receiver: an owner who keeps replacing
  receivers while an alert fires can send more. kurnik does not stop that; the mail server's own limits, and
  the administrator who knows the tenant, do.
- A tenant can also ask for a test alert, at most once a minute for all its receivers together: to at most 10
  addresses. If tenants ever write rules of their own, these must not make the alert `KurnikTestAlert`, which
  is sent without the usual wait.
- The address of a webhook is often its password. It stands in the object, readable by the tenant's owners
  and the platform's administrators, and in the backup of the management cluster.
- 0.2 offers tenants no object, console page or docs for alert rules of their own. The gateway would take
  rule groups from a tenant's `read` credential (decision 0031), which kurnik does not issue yet. It comes later, in a release not chosen yet
  ([#288](https://github.com/michalmedvecky/kurnik/issues/288); decided by the product owner on 2026-12-29).
