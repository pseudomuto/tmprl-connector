# Checking site health

**Who:** a global admin (a user with an admin claim on the platform account's identity provider). **Result:** the
customer sites that aren't healthy, and what changed on one of them.

Sites whose customers turned on monitoring (see
[Deploying the operator](../customer/deploying-the-operator.md#7-turn-on-site-health-monitoring-optional)) report the
health of their Temporal cluster with every heartbeat. The control plane keeps each site's current health and 90 days of
changes. Sites without monitoring have no health and don't show up here.

## Before you start

You need `ctl` signed in as a global admin: `ctl login --account platform --url <auth publicUrl>` (see
[Conventions](../README.md#conventions)). `ctl whoami` should list `GLOBAL_ADMIN`.

## 1. Find sites that need a look

```sh
ctl admin sites health --state unhealthy
```

Each row is a site in any account: its `ACCOUNT`, `SITE`, `HEALTH`, when the health `CHANGED`, and its `LAST CONTACT`.
Run it again with `--state degraded` and `--state unknown`, or without `--state` for every monitored site.

`unknown` means the platform can't tell. The site may be out of contact (its operator hasn't sent a heartbeat in over
three minutes, so its health reads as the `monitor` check, "no contact"), or its monitor may not be reporting. The next
step says which.

## 2. Look at one site

```sh
ctl admin sites get gcp-us-east1-001 --account k3x9q -o yaml
ctl admin sites events gcp-us-east1-001 --account k3x9q
```

`get` shows each check with its state and reason, and `events` lists the changes newest first: every time a check's
state or the overall state changed, when monitoring turned off (`monitoring off`), and when the site went quiet ("no
contact" on the `monitor` check).

Reasons are fixed strings, never addresses or raw errors from the customer's cluster. For the cause, the customer can
read the monitor's logs and `kubectl describe site <site>` on their side.

## If something goes wrong

- **`PermissionDenied` from `ctl admin sites`:** your context isn't a global admin's.
- **A site you expect is missing from `health`:** its monitoring is off, or its account is deleted.
  `ctl admin sites list --account <id>` shows every site of an account, with a `HEALTH` of `-` when monitoring is off.
