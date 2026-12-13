# 15. Site health is checked by a chart-installed monitor and rides the heartbeat

- Status: Proposed
- Date: 2026-12-10

## Context

The platform team and each account's users want to know, within about a minute, when a site's self-hosted Temporal
cluster is unhealthy, and eventually to be alerted. Customers with Prometheus can already alert on their own cluster;
what we add is opinionated, Temporal-aware checks we define and maintain.

Tasks can't host this. A task is a one-shot Job ([ADR-0011](0011-tasks-are-operator-gated-jobs.md)) with a run deadline,
one result, and a Temporal credentials copy that's never refreshed
([ADR-0012](0012-task-temporal-access-needs-both-sides.md)). Scheduling a task per check would take 5 to 15 minutes to
notice anything and write a task row per check. Something in the site's cluster has to run continuously, and its results
have to reach the control plane without a new way in.

## Decision

- **A monitor installed by the operator chart** (off by default) runs the checks every 15 seconds for each Site that
  opts in with `spec.monitoring`, and writes the results to that Site's `SiteHealth` resource. The checks and their
  thresholds ship in the image.
- **The monitor runs in its own namespace,** never the operator's (where the site credentials live) or the task
  namespace, and reads Secrets only there. The operator copies only each opted-in Site's Temporal credentials into it.
  Unlike a task's copy, this one is kept in sync with its source, since the monitor runs for a long time.
- **Health rides the heartbeat.** The operator reads `SiteHealth` and sends the checks on its next heartbeat
  ([ADR-0007](0007-unary-heartbeats-carry-task-delivery.md)); the site workflow records them in Postgres. The monitor
  never talks to the data plane and never holds the site's identity.
- **The overall state is always derived** from the checks by `internal/sitehealth`, never sent. When the monitor is
  stale or hasn't reported, the operator sends only the reserved `monitor` check, as unknown.
- **Changes are logged.** The control plane keeps each site's current health and a 90-day log of its changes, including
  monitoring turning off and a site going quiet, so notifications can be built on the log later.
- **The platform team sees every site** through a global-admin-only `siteadmin` service.

`AGENTS.md` has the rules.

## Alternatives considered

- **The monitor reports straight to the data plane** with a new RPC. The site's client key would go to a second workload
  that authenticates as the site, and there'd be a new site-facing service to secure.
- **The checks run in the operator.** The operator would dial the customer's Temporal and parse its responses in the
  process that holds every site's key.
- **The monitor reads the operator namespace's Secrets directly.** Simpler to install, but Kubernetes can't limit Secret
  reads to names the chart doesn't know, so the monitor, which parses responses from Temporal and Prometheus, could read
  every site's private key.
- **Scheduled one-shot tasks.** They fit the task model, but take minutes to notice a problem and write a row per check.
- **A long-running task.** It breaks the task model: the run deadline, the single result, and the short-lived
  credentials copy.

## Consequences

- Health is site-authored data reaching an activity, like a task report (an exception to
  [ADR-0009](0009-postgres-is-every-activitys-authority.md)), so the store checks it again with `internal/sitehealth`
  before storing it.
- The heartbeat now carries health as well as the operator's status, and health is only as fresh as the heartbeat. The
  data plane refuses a heartbeat whose health breaks the rules, which also loses its task delivery, so the rules and the
  state enum change in one order only: loosen or add on the data plane first, and never tighten past what deployed
  operators send.
- The site workflow gains a timer to notice a site going quiet, which changes its commands, so running site workflows
  are terminated on deploy ([ADR-0010](0010-workflows-are-not-versioned.md)).
- This doesn't change [ADR-0012](0012-task-temporal-access-needs-both-sides.md), which covers tasks: the monitor is a
  separate consumer of a Site's Temporal settings, with its own consent and its own copy.
- Customers who want monitoring create one more namespace and opt each Site in.
- A new or changed check needs a chart upgrade in every customer cluster, the cost tasks were designed to avoid.
