# Alerts by e-mail, Slack or webhook

kurnik watches every cluster that sends it metrics and raises an alert when a
node stops answering, a disk or a volume fills up, a container keeps
restarting, the quota is nearly used and so on. The console shows the alerts
that fire now. To hear of them without looking, a tenant's owner says where they
are sent, with an `AlertReceiver`.

## Send your alerts somewhere

In the console, open your tenant and press **Send alerts somewhere** under
**Where alerts are sent**. Fill in who or what is to get them; the console says
whether the platform accepts it. Then press **Send a test** and see that it
arrives. The rest of this section does the same with files.

By e-mail, for the tenant `team-a`:

```yaml
apiVersion: kurnik.run/v1alpha1
kind: AlertReceiver
metadata:
  name: on-call
  namespace: tenant-team-a
spec:
  email:
    to: [ops@example.com]
```

To a Slack channel, critical alerts only. Make an incoming webhook in Slack and
copy its address:

```yaml
apiVersion: kurnik.run/v1alpha1
kind: AlertReceiver
metadata:
  name: slack
  namespace: tenant-team-a
spec:
  minSeverity: critical
  webhook:
    url: https://hooks.slack.com/services/...
    format: slack
```

`format: slack` also fits what takes Slack's messages, such as Mattermost and
Rocket.Chat. With `format: json` the webhook gets
[Alertmanager's own format](https://prometheus.io/docs/alerting/latest/configuration/#webhook_config),
for a program of yours or a service that reads it.

```shell
kubectl apply -f receiver.yaml
kubectl -n tenant-team-a get alertreceivers
```

**Check:** `READY` is `True` within seconds. That means that kurnik sends alerts
there, not that one has arrived; for that, send a test. If it is `False`,
`kubectl -n tenant-team-a describe alertreceiver on-call` says why and what to do.

Send a test alert, to this receiver only:

```shell
kubectl -n tenant-team-a annotate alertreceiver on-call --overwrite \
  kurnik.run/test-alert="$(date -u +%FT%TZ)"
kubectl -n tenant-team-a get alertreceiver on-call --watch
```

**Check:** `TESTED` goes to `Unknown` and, within four minutes, to `True` once the
mail server or the webhook has taken the message. See that it is there: a mail
can still end in spam or come back. If it is `False`,
`kubectl -n tenant-team-a describe alertreceiver on-call` says why under
`TestDelivered`.

A tenant has one test at a time, and at most one a minute; others wait for their
turn. A script waits until `.status.lastTest` is the value of the annotation. Try
it at a quiet time: an alert that goes out at the same moment can be taken for
the test.

What to expect:

- One message has all the alerts that fire, and those that ended since the last
  one. The first comes about half a minute after an alert fires, the next at
  most every 5 minutes when something changed. Alerts that go on are repeated
  after 12 hours.
- A tenant has at most 10 receivers, an e-mail receiver at most 10 addresses.
- **The address of a webhook is often a password.** Everyone who owns the tenant
  can read it, and so can the platform's administrators. Keep the file out of a
  public repository.
- Delete the receiver to stop: `kubectl -n tenant-team-a delete alertreceiver
  on-call`.

| Refused with | What to do |
| --- | --- |
| `[MailServerMissing]` | The installation has no mail server. Ask its administrator, or use a webhook. |
| `[WebhookAddressNotAllowed]` | Give an https address on the internet, or ask the administrator to allow your server's network. |
| `[TooManyAlertReceivers]` | Delete a receiver, or add the address to one that you have. |
| `[AlertingSettingsInvalid]` | The administrator has to set the options below again. |

## For the administrator

**The mail server.** Tenants' mail goes through one server that you name. They
never see its password:

```shell
kurnik monitoring --alert-smtp-host mail.example.com:587 \
  --alert-smtp-from kurnik@example.com \
  --alert-smtp-user kurnik --alert-smtp-password-file mail-password
```

`kurnik init` takes the same options. Port 465 uses TLS from the start, any other
port STARTTLS; the server needs a certificate that a public CA signed. For a
relay in your own network without TLS, give `--alert-smtp-insecure` and no user.
kurnik signs in to the server, without sending anything, and warns when that
fails. It does so from the machine where you run it: a CA that only this machine
trusts passes the check, but the mail is not sent. Give all the
`--alert-smtp-*` options each time; a run without the user removes it.

Tenants choose who gets the mail, and it is sent in your installation's name. Use
a sender made for this, and a limit on the mail server if you do not know your
tenants.

**Webhooks in your own network.** The management host opens the connections, so
webhooks reach only the internet. For a chat server of your own, allow its
address:

```shell
kurnik monitoring --alert-webhook-allow 10.20.30.40/32
```

Several networks are separated by commas, and they replace those of an earlier
run. The server needs a certificate that a public CA signed, also in your own
network; with another one, no alert arrives. Allow as little as you can: every
tenant can then send requests to these addresses, on any port, over https.
kurnik never lets webhooks reach the Proxmox hosts, the management cluster's
nodes or a tenant's network, even inside a network that you allow. It does not
know your own S3 store, a virtual address of the management cluster's API, or the
networks of its pods and Services when you run your own management cluster and
its nodes do not report them. Keep those out.

Without these options a later run keeps what was set. `--alert-smtp-host none`
and `--alert-webhook-allow none` take the settings away.
