# 10. Workflows aren't versioned; incompatible runs are terminated on deploy

- Status: Accepted
- Date: 2026-12-03

Recorded after the fact from commits `80208c1` (the policy) and `02eb35a` (the task sweeper).

## Context

Temporal replays a workflow's history against the current code, so a change to a workflow that alters its commands
breaks the runs already in flight. The usual answer, `workflow.GetVersion` branches, keeps every old code path alive
for as long as a run might replay it. There are no users yet, and every workflow can rebuild its state from Postgres
([ADR-0009](0009-postgres-is-every-activitys-authority.md)).

## Decision

- Workflows aren't versioned: no `workflow.GetVersion` shims.
- When a change can't replay old histories, the upgrade terminates the affected running workflows, and the release
  says so (the admin playbook's upgrade section).
- Terminated workflows come back on their own: a site workflow restarts on the site's next heartbeat through
  update-with-start, and a task workflow restarts from its row through `taskwf.Client.Start`.
- The task sweeper (one `task-sweeper` workflow per namespace, started by every worker at startup and every 5 minutes)
  restarts the workflow of every unfinished task, so a terminated or never-started task recovers within about 5
  minutes plus one sweep. Terminating the sweeper itself is safe for the same reason.

## Alternatives considered

- **`workflow.GetVersion` branches.** The standard approach, but it keeps dead code paths around and adds a
  compatibility surface we don't need while there are no users.

## Consequences

- Workflow code stays simple, with one code path.
- Some upgrades need an operational step (terminate, then let things restart) and a rollout of the worker and the
  data plane together when their message shapes change.
- A workflow's in-memory state must always be rebuildable from Postgres or its next input; anything held only in a
  workflow is lost on termination.
- Revisit once there are users, since the case for skipping versioning rests on there being none.
