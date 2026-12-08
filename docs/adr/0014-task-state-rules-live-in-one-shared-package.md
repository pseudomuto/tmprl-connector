# 14. Task state rules live in one shared package

- Status: Accepted
- Date: 2026-12-07

## Context

The task state machine and the rules for a site's report are one concept, but every package on the report path kept its
own copy of part of it: the store's state constants and transition checks, the schema's CHECK and the SQL literals, the
task workflow's phase booleans, `taskwf`'s plain-string states, and each plane's own enum maps and reason limits.
Nothing tied the copies together, so changing one compiled and passed its own tests while the others drifted. The
`taskresult` package already showed the fix for one slice, a root package every plane shares, but it covers only the
result's shape.

## Decision

- **One root package, `internal/taskstate`,** owns the set of task states, their phases (waiting, delivered, finished),
  which states a site may report, the allowed report moves, and every rule a report must pass. It depends only on
  `taskresult` and has no Temporal, gRPC, or database imports. `AGENTS.md` has the package's boundary.
- **The store still decides.** It applies the rules under the task's row lock, so ADR-0009 holds: `taskstate` says what
  the rules are, and the store, which owns ownership checks, the choice of write, and the deadlines, says what happens.
- **Encodings that can't import Go stay where they are** (SQL, the schema CHECK, proto rules, each plane's enum map) and
  get tests pinned to `taskstate`, so drift fails a test instead of production.
- **No port for Temporal.** The existing Temporal test suite with a worker and the real store covers the report path end
  to end.

## Alternatives considered

- **A `Submitter` port with an in-memory store,** so the report path could be tested without Postgres. It would be a
  second copy of how reports are stored, and no production caller needs to swap implementations.
- **A data-driven state machine** (a transition table the store, workflow, and planes all read). It would turn a handful
  of rules that read well as code into configuration, and the encodings that can't import Go would still need pinning
  tests anyway.
- **Leaving the copies in place and adding more tests.** The tests would be spread over the same copies, with nothing
  making a change in one place reach the others.

## Consequences

- A change to a state, a phase, a reportable state, or a report rule is made once, and a pinning test fails on any
  encoding that didn't follow.
- Every plane that handles a task state depends on one more internal package, the same way they already depend on
  `taskresult`.
- The store's `TaskState` and its sentinels become aliases of the `taskstate` ones, so existing callers keep compiling.
- Replacing the task workflow's snapshot bools with a state breaks replay of running task workflows;
  `taskwf.Report.State` stays a string on the wire. Under ADR-0010, running task workflows are terminated on deploy and
  the sweeper restarts them.
- Deadlines (`TaskDeliveryDeadline`, `TaskReportTimeout`) stay in the store: they are control plane policy, not shared
  rules. We would revisit this if a second plane needed them.
