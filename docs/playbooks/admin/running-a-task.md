# Running a task

**Who:** a global admin (a user with an admin claim on the platform account's identity provider). **Result:** a task
that runs once on one customer site, and its outcome, read back from the control plane.

A task is a one-off job the platform asks a site to run. The control plane records it, the site's operator picks it up
with its next heartbeat, runs it as a Kubernetes Job in the cluster, and reports back. The customer decides what's
allowed: the operator runs a task only if the customer turned tasks on (see
[Deploying the operator](../customer/deploying-the-operator.md#6-enable-tasks-optional)) and listed the task's image on
its `Site`.

## Before you start

You need:

- `ctl` signed in as a global admin: `ctl login --account platform --url <auth publicUrl>` (see
  [Conventions](../README.md#conventions)). `ctl whoami` should list `GLOBAL_ADMIN`.
- The customer's account ID and the site's ID (ask the customer; `ctl admin accounts list` shows account IDs, and the
  `ACCOUNT` column of `kubectl get sites` on their cluster shows the one a site belongs to).
- The customer's agreement that the kind you're about to run may run. Tasks run in their cluster with permissions they
  granted.

## 1. See which kinds exist

```sh
ctl admin tasks kinds
```

Each row is a kind you can create: its `NAME`, a `DESCRIPTION`, the `IMAGE` its Job runs, and the `PERMISSIONS` the task
needs in the customer's task namespace (as `verb group/resource[/name]`; core group resources omit the group, as in
`update secrets`). There are two kinds:

- `noop` runs the image the control plane's `tasks.images.noop` names (busybox in the local setup) as a non-root user
  and exits with no result. It's for checking that a site can run tasks at all.
- `get-site-details` reports the customer's self-hosted Temporal cluster: its version, topology, namespaces, and
  throughput, for sizing a move to Temporal Cloud. It needs Temporal access, which the customer shares through the
  `Site`'s `spec.temporal` (see
  [Sharing Temporal access with tasks](../customer/deploying-the-operator.md#sharing-temporal-access-with-tasks-optional)),
  with its image in both `spec.tasks.allowedImages` and `spec.temporal.allowedImages`. Without that, the task fails
  without running. Throughput comes from Prometheus when the customer adds `spec.temporal.prometheus`, and from an
  estimate otherwise.

Kinds are offered by the control plane's `tasks.images` setting; one with no image there isn't listed.

## 2. Create the task

```sh
ctl admin tasks create --account k3x9q --site gcp-us-east1-001 --kind noop
```

The output is the new task's row; note its `ID`. Two options are available:

- `--params '<json object>'` gives the kind its parameters. It must be a JSON object, and `ctl` refuses anything else
  before it contacts the server. `noop` takes none. `get-site-details` takes `window`, how far back to measure
  throughput, in whole seconds with an `s` suffix: `--params '{"window":"259200s"}'` is 3 days. It must be from `3600s`
  (1 hour) to `2592000s` (30 days), and defaults to 7 days. Other forms, such as `"72h"`, are refused with
  `a parameter has the wrong type or value`.
- `--retention <duration>` (such as `72h`) sets how long the control plane and the site keep the task once it's done.
  The default is 24h, and it must be from 1h to 720h.

## 3. Follow it

```sh
ctl admin tasks get <task-id> --account k3x9q
```

`get` adds a `FINISHED` column to the row. A task moves through these states:

| State       | Meaning                                                                                                                                     |
| ----------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| `BLOCKED`   | It can't be delivered yet; the `REASON` column says why (see [Troubleshooting](#troubleshooting)). It moves on by itself once that's fixed. |
| `PENDING`   | Waiting for the site to pick it up with its next heartbeat.                                                                                 |
| `ACCEPTED`  | The operator has it and is checking it.                                                                                                     |
| `RUNNING`   | The Job is running.                                                                                                                         |
| `SUCCEEDED` | The Job finished well. The result, if the kind has one, is on the task.                                                                     |
| `FAILED`    | The `REASON` column says why (see [Troubleshooting](#troubleshooting)).                                                                     |
| `CANCELLED` | Someone cancelled it.                                                                                                                       |
| `EXPIRED`   | The site didn't accept it within 7 days.                                                                                                    |

A `BLOCKED` task's reason says what to fix:

| Reason                        | Fix                                                                                                                                                                                                                   |
| ----------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `site hasn't reported yet`    | The site's operator has never sent a heartbeat (any heartbeat sets it, tasks on or not). Check that the operator is running and the `Site` is `Ready`.                                                                |
| `site has tasks disabled`     | The customer hasn't set `spec.tasks` on the `Site`, or the operator has no `tasks.namespace`. They enable tasks in step 6 of [Deploying the operator](../customer/deploying-the-operator.md#6-enable-tasks-optional). |
| `site doesn't allow <images>` | The kind's image isn't in the `Site`'s `spec.tasks.allowedImages`. The customer adds it.                                                                                                                              |

To list tasks instead of getting one, `ctl admin tasks list --account k3x9q` shows the newest first; narrow it with
`--site <id>` and `--state <state>` (a state's name in any case, such as `blocked` or `RUNNING`; anything else is an
error that lists the valid names).

## 4. Read the result

A task's result is a JSON object. The table doesn't show it; read it with `-o json` (or `-o yaml`):

```sh
ctl admin tasks get <task-id> --account k3x9q -o json | jq .task.result
```

`null` means the kind produced no result (`noop` never does). Results never carry secrets: a kind whose output is secret
keeps it in the customer's cluster and returns only what's safe to send.

### Reading a get-site-details report

The result is one JSON object (`schemaVersion` 1). From a run against the local dev server, trimmed:

```json
{
  "schemaVersion": 1,
  "collectedAt": "2026-12-05T02:32:26Z",
  "window": "168h",
  "cluster": {"name": "active", "serverVersion": "1.32.2", "historyShardCount": 1, "persistenceStore": "sqlite",
              "visibilityStore": "sqlite", "clusters": [...], "error": ""},
  "nodes": {"frontend": 1, "history": 1, "matching": 1, "worker": 1, "error": ""},
  "versions": [{"version": "1.32.2", "nodes": 1}],
  "throughput": {"source": "prometheus", "coverage": "4714s", "totalAvgAps": 0.0918, "totalPeakAps": 0.1228,
                 "error": ""},
  "namespaces": [
    {"name": "default", "state": "registered", "retention": "24h", "archival": false, "global": false,
     "customSearchAttributes": 0, "openWorkflows": 8, "startedInWindow": 12, "countedOver": "24h",
     "avgAps": 0.0918, "peakAps": 0.1228, "apsSource": "prometheus", "error": ""}
  ],
  "namespacesTruncated": 0
}
```

- `cluster` is the frontend's `GetClusterInfo`, plus every cluster it replicates with. It's the only section the task
  can't do without: if `GetClusterInfo` fails, the task fails with no result.
- `nodes` counts the cluster's processes per role, from the admin API.
- `versions` counts the processes running each server version, from Prometheus' `build_information`. Without it, it's
  the frontend's version alone with `nodes` `null`: the API can't tell which node runs which version.
- `throughput` is in actions per second (APS). Its `source` is `prometheus` when the totals were measured, and
  `estimate` otherwise:
  - Measured averages are the window's actions over `coverage`, the part of the window Prometheus holds data for (less
    than `window` when its retention is shorter, or the server started since). `totalAvgAps` is the sum of every
    namespace's measured average, `temporal-system` included.
  - Measured peaks are the highest 5-minute rate, sampled every step, or the 5-minute rate at `collectedAt` when that's
    higher. The step is the window over 720, rounded up to whole minutes and at least 5 minutes (14 minutes for a 7-day
    window, 60 for 30 days), which keeps the queries cheap on a big Prometheus. A burst shorter than the step can fall
    between samples, so a peak can read lower than its average.
  - The estimate is workflows started in the window times their mean history length, spread over the window. It's rough,
    and there are no peaks (`null`). It's used when the `Site` has no `spec.temporal.prometheus`, or when `error` says
    Prometheus didn't work, and for any namespace Prometheus has no series for.
- `namespaces` lists at most 500, busiest first, then those whose APS is unknown. `namespacesTruncated` counts the rest,
  including any dropped to keep the report under 256 KiB (long namespace names). `temporal-system` is left out of the
  list, but measured totals include it. In each namespace:
  - `apsSource` says where its `avgAps` came from, `prometheus` or `estimate`, so a measured report still shows which
    namespaces were estimated. It's left out when `avgAps` is `null`.
  - `countedOver` appears when the namespace's retention is shorter than the window. Workflows that closed before the
    retention are deleted, so `startedInWindow` and the estimate count only the retention (`"24h"`, say) and spread the
    estimate over it.

`null` means unknown, never zero: a `null` `avgAps` is a namespace the report couldn't measure or estimate (an estimate
needs closed workflows to sample history lengths from), and `0` is a measured zero.

Each section that fails records a fixed error and the rest of the report still goes out. The cause is only in the Job's
log on the customer's cluster (`kubectl -n <task namespace> logs job/task-<task-id>`), so ask the customer for it when
you need more. The errors:

| Error                                | Where                                              | Means                                                                                                                                                                                                                          |
| ------------------------------------ | -------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `permission denied`                  | `cluster`, `nodes`, a namespace, `namespacesError` | The Temporal server's authorizer refused the call. A custom authorizer often refuses the admin API, so `nodes` has this while the rest works. The customer can grant it, or you can size without node counts.                  |
| `not supported by this server`       | the same                                           | The server doesn't implement the call (an older or trimmed-down server).                                                                                                                                                       |
| `advanced visibility isn't enabled`  | a namespace                                        | The server's visibility store can't count workflows, so `openWorkflows` and `startedInWindow` are `null`, and so is an estimated `avgAps`. Ask for Prometheus instead.                                                         |
| `request failed`                     | `cluster`, `nodes`, a namespace, `namespacesError` | Any other failure, including a call that took over 30 seconds.                                                                                                                                                                 |
| `prometheus query failed`            | `throughput`                                       | Prometheus didn't answer a query (unreachable, an auth error, a query that took over 2 minutes). The report fell back to the estimate.                                                                                         |
| `metric not found`                   | `throughput`                                       | Prometheus answered but has no `action` series for this cluster: a selector that matches nothing, or a server that doesn't emit the metric. The report fell back to the estimate; it never reports a measured 0 it didn't see. |
| `the server repeated a page token`   | `cluster`, `namespacesError`                       | The Temporal server sent a page token it had already sent while listing clusters or namespaces, so the listing stopped instead of looping. Ask the customer for the Job's log.                                                 |
| `the server returned too many pages` | `cluster`, `namespacesError`                       | Listing clusters (more than 10 pages) or namespaces (more than 100 pages, about 10,000 namespaces) didn't finish, so the listing stopped. The Job's log says which.                                                            |

`namespacesError` appears only when listing namespaces failed; then `namespaces` is `null`.

## 5. Cancel a task

```sh
ctl admin tasks cancel <task-id> --account k3x9q
```

It asks for confirmation; `--yes` skips that, and without `--yes` it refuses to run when its input isn't a terminal.
Cancelling a task that hasn't been delivered cancels it right away. A task the site already has is asked to stop: its
state reads `ACCEPTED (cancelling)` or `RUNNING (cancelling)` until the operator deletes the Job and reports
`CANCELLED`. If the site never reports back, it fails as `site stopped reporting` (see
[Troubleshooting](#troubleshooting)).

## 6. Check it worked

For `noop`, `ctl admin tasks get` should reach `SUCCEEDED` within a heartbeat interval or two of the site picking it up.
`get-site-details` takes seconds on a small cluster and longer with many namespaces; its Job's deadline is 15 minutes.
The customer can see the same task as an account user with `ctl tasks get <task-id>` or `ctl tasks list`, and on their
cluster as a `Task` (`kubectl -n <task namespace> get tasks`).

## Troubleshooting

- **`BLOCKED`:** see the reasons in step 3.
- **`PENDING` for a long time:** the site isn't heartbeating, or its operator can't reach the data plane. Check the
  `Site`'s `Ready` condition on their cluster.
- **`FAILED`:** the `REASON` explains. An operator that refuses a task names the rule it broke (an image outside
  `allowedImages`, or a manifest the operator won't run) or the permission its task ServiceAccount lacks; the customer
  fixes their RBAC or allowlist and you create a new task. These reasons are different:
  - `site stopped reporting`: the site went 24 hours without reporting on an `ACCEPTED` or `RUNNING` task. Its operator
    or cluster is down; the Job may still have run.
  - `Job has reached the specified backoff limit` on a `get-site-details` task: the report couldn't be made at all. It
    needs the frontend's `GetClusterInfo` and to write its result; anything else that fails only marks a section.
    Usually Temporal is unreachable from the task namespace (a wrong `spec.temporal.hostPort`, TLS settings, or a
    NetworkPolicy), or the `Site` shares a token without TLS. The cause is in the Job's log on the customer's cluster,
    as in `transport: Error while dialing: dial tcp 10.96.247.97:1: connect: connection refused`.
  - `invalid result`: the reason ends with this (a failed Job gives `<message>; invalid result`) when the Job's result
    wasn't one the control plane accepts (a JSON object of at most 256 KiB, with numbers that fit a float64, nested at
    most 64 levels). The operator reports the task `FAILED` with no result.
- **`EXPIRED`:** no site accepted the task within 7 days. Fix why it was `BLOCKED` or `PENDING` and create a new one.
- **`Ended` on the cluster:** a `Task` whose phase is `Ended` there means the control plane already finished the task
  (it was cancelled, expired, or failed on its side), so the operator stopped reporting it. It isn't an error on the
  cluster; look at the task in `ctl admin tasks get` for the outcome.
- **`PermissionDenied` from `ctl admin tasks`:** your context isn't a global admin's.
