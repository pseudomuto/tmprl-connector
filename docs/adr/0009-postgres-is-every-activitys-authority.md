# 9. Postgres is every activity's authority

- Status: Accepted
- Date: 2026-12-02

Recorded after the fact from the site tasks design of 2026-12-02 (this rule was added after the first phase's review).

## Context

Anything holding the Temporal namespace's credentials, including the data plane
([ADR-0008](0008-data-plane-reaches-control-plane-through-temporal.md)), can start workflows, send signals, and poll the
task queue to schedule activities with any arguments. Workflow inputs and activity arguments can't be trusted.

## Decision

- **The Postgres row is the source of a task.** `CreateTask` writes the row first, then starts the workflow. A task
  workflow started for an ID with no row has nothing to act on and delivers nothing.
- **Workflows take their identity only from their IDs** (`site/<account-id>/<site-id>`, `task/<account-id>/<task-id>`),
  never from input or an update's arguments.
- **Activities take only IDs**, read what they act on from Postgres, and change state only through the store's guarded
  transitions, which lock the row and refuse any move the current state doesn't allow.
- **Signals carry no data:** a nudge only tells a workflow to re-read its row.
- The one exception is a site's report, whose authority is the reporting site; the store still decides whether the site
  owns the task and whether the transition is allowed.

`AGENTS.md`'s security invariants have the full list of transitions.

## Alternatives considered

None were recorded. The rule came out of the first phase's review, which found that activities can't tell who scheduled
them, so any design that trusts workflow input, workflow state, or activity arguments lets the namespace's credentials
stand in for the control plane.

## Consequences

- Credentials for the namespace can't be turned into writes the state machine doesn't allow.
- Every state change is a Postgres transaction, and activities do more reads than they would with trusted inputs.
- Terminating workflows is safe: the rows are intact, and a workflow restarted for a row picks up from it.
