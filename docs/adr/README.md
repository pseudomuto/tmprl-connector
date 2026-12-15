# Architecture decision records

An architecture decision record (ADR) says what we decided, why, and what we turned down. `AGENTS.md` states the rules
the code must follow; the ADRs here hold the reasoning behind the big ones, so the reasons live in the repo instead of
in someone's head (or someone's agent's memory), and new work can be checked against them.

## When to write one

A change makes an architectural choice, and needs an ADR, when it:

- changes or adds a security invariant, a trust boundary, or a principal;
- moves or adds ownership: which package or process owns data, talks to an external system, or holds a credential;
- adds an external system or a significant dependency;
- changes how components talk (new APIs between planes, transports, delivery models);
- picks between real alternatives that someone could reasonably revisit later (the "why didn't we just..." test).

Bug fixes, refactors inside a package, and new instances of an existing pattern (a new task kind, a new RPC on an
existing service) don't need one.

Write it in the same change as the code it explains, starting from [the template](template.md), and add it to the index
below.

## Lifecycle

| Status            | Meaning                                           |
| ----------------- | ------------------------------------------------- |
| `Proposed`        | Drafted, waiting for a maintainer to accept it    |
| `Accepted`        | In force; code and `AGENTS.md` must agree with it |
| `Superseded by N` | Replaced by ADR N; kept for the history           |
| `Deprecated`      | No longer in force, and nothing replaced it       |

Once an ADR is accepted, only its status lines change. To change a decision, write a new ADR that says what it
supersedes, mark the old one `Superseded by N`, and update both index rows, all in one change. Numbers are never reused.

ADRs recorded after the decision was made say so under their metadata ("Recorded after the fact from the design of
YYYY-MM-DD.") and carry the original decision's date.

## Finding the ones that apply

Each row lists the paths its ADR governs. Before changing code under one of them, read the accepted ADRs listed for it.
Some decisions also constrain code that doesn't exist yet (a new API between the planes, a new principal), so skim the
titles too.

## Index

| #    | Title                                                                                                                                   | Status   | Areas                                                                                                                                                                                                                                                               |
| ---- | --------------------------------------------------------------------------------------------------------------------------------------- | -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 0001 | [Record architecture decisions](0001-record-architecture-decisions.md)                                                                  | Accepted | `docs/adr/`, `AGENTS.md`                                                                                                                                                                                                                                            |
| 0002 | [One principal kind per plane](0002-one-principal-kind-per-plane.md)                                                                    | Accepted | `internal/identity`, `internal/server`, `controlplane/internal/api`, `dataplane/internal/api`, `controlplane/api`, `dataplane/api`                                                                                                                                  |
| 0003 | [Dex is the identity broker and the only identity provider store](0003-dex-is-the-identity-broker.md)                                   | Accepted | `controlplane/internal/dex`, `internal/identity`, `controlplane/internal/authhttp`                                                                                                                                                                                  |
| 0004 | [Global admin comes only from the platform account](0004-global-admin-only-from-the-platform-account.md)                                | Accepted | `internal/identity`, `controlplane/internal/api`, `internal/server`                                                                                                                                                                                                 |
| 0005 | [Trust data reloads by polling and keeps the last good state](0005-trust-data-polls-and-keeps-last-good.md)                             | Accepted | `internal/identity`, `controlplane/internal/dex`                                                                                                                                                                                                                    |
| 0006 | [Site identity lives in the leaf certificate, whose key never leaves the customer](0006-site-identity-lives-in-the-leaf-certificate.md) | Accepted | `internal/identity`, `internal/server`, `controlplane/internal/api`, `dataplane/internal/api`, `operator/internal/reconciler/sitecreds`, `controlplane/internal/ctl`                                                                                                |
| 0007 | [Heartbeats are unary RPCs, and task delivery rides on their responses](0007-unary-heartbeats-carry-task-delivery.md)                   | Accepted | `dataplane/api/status`, `dataplane/api/taskreports`, `dataplane/internal/api`, `operator/internal/reconciler/sites`, `internal/temporal/sitewf`, `controlplane/internal/workflows/site`, `operator/api/v1alpha1`                                                    |
| 0008 | [The data plane reaches control plane state only through Temporal](0008-data-plane-reaches-control-plane-through-temporal.md)           | Accepted | `dataplane/`, `internal/temporal`, `controlplane/internal/worker`, `controlplane/internal/store`                                                                                                                                                                    |
| 0009 | [Postgres is every activity's authority](0009-postgres-is-every-activitys-authority.md)                                                 | Accepted | `controlplane/internal/workflows`, `controlplane/internal/store`, `internal/temporal/sitewf`, `internal/temporal/taskwf`                                                                                                                                            |
| 0010 | [Workflows aren't versioned; incompatible runs are terminated on deploy](0010-workflows-are-not-versioned.md)                           | Accepted | `controlplane/internal/workflows`, `controlplane/internal/worker`, `internal/temporal`                                                                                                                                                                              |
| 0011 | [Tasks are generated Jobs that the operator gates](0011-tasks-are-operator-gated-jobs.md)                                               | Accepted | `controlplane/internal/tasks`, `operator/internal/tasks`, `operator/internal/reconciler/tasks`, `operator/internal/reconciler/sites`, `charts/tmprl-connector`, `operator/api/v1alpha1`                                                                             |
| 0012 | [A task's Temporal access needs both the kind and the site to agree](0012-task-temporal-access-needs-both-sides.md)                     | Accepted | `operator/internal/tasks`, `operator/internal/reconciler/tasks`, `operator/api/v1alpha1`, `controlplane/internal/tasks`, `tasks/`                                                                                                                                   |
| 0013 | [Login is served through the control plane's auth listener](0013-login-through-the-control-plane.md)                                    | Accepted | `controlplane/internal/authhttp`, `controlplane/internal/ctl`, `internal/identity`                                                                                                                                                                                  |
| 0014 | [Task state rules live in one shared package](0014-task-state-rules-live-in-one-shared-package.md)                                      | Accepted | `internal/taskstate`, `controlplane/internal/store`, `controlplane/internal/workflows/task`, `internal/temporal/taskwf`, `dataplane/internal/api`, `operator/internal/dataplane`, `operator/internal/reconciler/tasks`                                              |
| 0015 | [Site health is checked by a chart-installed monitor and rides the heartbeat](0015-site-health-rides-the-heartbeat.md)                  | Proposed | `internal/sitehealth`, `internal/temporalconn`, `operator/internal/monitor`, `operator/internal/reconciler/sites`, `operator/api/v1alpha1`, `dataplane/api/status`, `controlplane/internal/workflows/site`, `controlplane/internal/store`, `charts/tmprl-connector` |
| 0016 | [Managed Temporal clusters are desired state that the operator gates](0016-managed-temporal-clusters-are-desired-state.md)              | Proposed | `operator/api/v1alpha1`, `operator/internal/clusters`, `operator/internal/reconciler/sites`, `charts/tmprl-connector`, `controlplane/internal/store`, `dataplane/api/status`                                                                                        |
