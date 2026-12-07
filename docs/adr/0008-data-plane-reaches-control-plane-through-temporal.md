# 8. The data plane reaches control plane state only through Temporal

- Status: Accepted
- Date: 2026-12-02

Recorded after the fact from the site tasks design of 2026-12-02.

## Context

Only the control plane talks to Postgres. Before site tasks, the data plane only logged heartbeats; with tasks, a
heartbeat needs to record site status and return the site's tasks, and a report needs to update a task, all of which
is control plane state.

## Decision

- The data plane is a Temporal client of the control plane's namespace, and that's its only link to control plane
  state. A heartbeat is an update-with-start on the site's workflow, and a report is an update-with-start on the
  task's workflow. It never connects to Postgres.
- The account (and, for heartbeats, the site) in every workflow ID the data plane uses (`sitewf.WorkflowID`,
  `taskwf.WorkflowID`) comes from the caller's verified tenant, never from the request. A report names its task, and
  the store refuses a task the reporting site doesn't own, so a site can only act on its own site and tasks.
- Only `controlplane worker` executes workflows and activities; the servers and the data plane are only clients. All
  Temporal client and workflow ID construction lives in `internal/temporal`.
- Temporal is the deployer's choice (self-hosted or Temporal Cloud), through config.

## Alternatives considered

- **A new internal control plane API the data plane calls.** Another authenticated surface to build and secure.
- **The data plane connects to Postgres.** Forbidden: only the control plane talks to the database.

## Consequences

- No new service, and workflow histories give each site and task a timeline.
- A report for a task ID with no row still starts a short workflow run before the store says `NotFound`, so a site
  can churn runs; the data plane's per-site rate limit bounds it.
- Temporal is on the heartbeat's path: if it's unreachable, heartbeats fail with `Unavailable`.
- The data plane holds credentials for the control plane's Temporal namespace, and so can schedule activities. That
  is why activities trust only Postgres ([ADR-0009](0009-postgres-is-every-activitys-authority.md)).
- Workflow and message shapes are a contract between separately deployed processes (see
  [ADR-0010](0010-workflows-are-not-versioned.md)).
