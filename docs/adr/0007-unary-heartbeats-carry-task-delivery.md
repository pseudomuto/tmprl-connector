# 7. Heartbeats are unary RPCs, and task delivery rides on their responses

- Status: Accepted
- Date: 2026-11-30

Recorded after the fact from the sites design of 2026-11-30 and the site tasks design of 2026-12-02.

## Context

The operator has to tell the data plane its site is alive, and later learned to receive tasks and report on them.
Everything crosses customer egress, which may include proxies and load balancers we don't control, and a revoked site
must stop being served promptly.

## Decision

- The operator's `Site` reconciler sends one unary `status.v1.StatusService.Heartbeat` per reconcile and requeues itself
  after `spec.heartbeatInterval`.
- Tasks are pulled: the heartbeat's response carries the site's pending tasks and the cancellations it should act on.
  The heartbeat can narrow what's returned, but the response comes only from Postgres (see
  [ADR-0009](0009-postgres-is-every-activitys-authority.md)).
- Reports on a task are a separate unary RPC (`taskreports.v1.TaskReportsService.Report`), not part of the heartbeat.

## Alternatives considered

- **A long-lived stream.** Revocation is checked only when the stream opens, and proxy idle timeouts break it. Its
  advantage, instant disconnect detection, only matters once site status exists.
- **Pushing tasks over a stream from the data plane.** Same problems; long-lived streams through customer egress are
  fragile.
- **A goroutine per `Site` in the operator.** We'd own its lifecycle on create, update, and delete; requeueing is
  idiomatic and picks up interval changes for free.
- **Reports on the heartbeat.** Large results would bloat the site workflow's history.

## Consequences

- Every call is authenticated and denylist-checked, and no long-lived connections need proxy tuning.
- The operator authenticates with mTLS only, so it needs end-to-end TLS to the data plane and doesn't work through a
  TLS-terminating proxy, even though the data plane accepts assertions
  ([ADR-0006](0006-site-identity-lives-in-the-leaf-certificate.md)).
- A task waits up to one heartbeat interval before delivery, and deliveries are at least once, so the operator ignores a
  task it already has.
- At most a fixed number of tasks ride on one heartbeat; a backlog drains over several.
