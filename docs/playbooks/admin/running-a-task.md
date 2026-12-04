# Running a task

**Who:** a global admin (a user with an admin claim on the platform account's identity provider).
**Result:** a task that runs once on one customer site, and its outcome, read back from the control plane.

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
`update secrets`). The only kind today is `noop`, which runs the image the control plane's `tasks.images.noop` names
(busybox in the local setup) as a non-root user and exits with no result. It's for checking that a site can run tasks at
all.
Kinds are offered by the control plane's `tasks.images` setting; one with no image there isn't listed.

## 2. Create the task

```sh
ctl admin tasks create --account k3x9q --site gcp-us-east1-001 --kind noop
```

The output is the new task's row; note its `ID`. Two options are available:

- `--params '<json object>'` gives the kind its parameters. It must be a JSON object, and `ctl` refuses anything else
  before it contacts the server. `noop` takes none.
- `--retention <duration>` (such as `72h`) sets how long the control plane and the site keep the task once it's done.
  The default is 24h, and it must be from 1h to 720h.

## 3. Follow it

```sh
ctl admin tasks get <task-id> --account k3x9q
```

`get` adds a `FINISHED` column to the row. A task moves through these states:

| State | Meaning |
| --- | --- |
| `BLOCKED` | It can't be delivered yet; the `REASON` column says why (see [Troubleshooting](#troubleshooting)). It moves on by itself once that's fixed. |
| `PENDING` | Waiting for the site to pick it up with its next heartbeat. |
| `ACCEPTED` | The operator has it and is checking it. |
| `RUNNING` | The Job is running. |
| `SUCCEEDED` | The Job finished well. The result, if the kind has one, is on the task. |
| `FAILED` | The `REASON` column says why (see [Troubleshooting](#troubleshooting)). |
| `CANCELLED` | Someone cancelled it. |
| `EXPIRED` | The site didn't accept it within 7 days. |

A `BLOCKED` task's reason says what to fix:

| Reason | Fix |
| --- | --- |
| `site hasn't reported yet` | The site's operator has never sent a heartbeat (any heartbeat sets it, tasks on or not). Check that the operator is running and the `Site` is `Ready`. |
| `site has tasks disabled` | The customer hasn't set `spec.tasks` on the `Site`, or the operator has no `tasks.namespace`. They enable tasks in step 6 of [Deploying the operator](../customer/deploying-the-operator.md#6-enable-tasks-optional). |
| `site doesn't allow <images>` | The kind's image isn't in the `Site`'s `spec.tasks.allowedImages`. The customer adds it. |

To list tasks instead of getting one, `ctl admin tasks list --account k3x9q` shows the newest first; narrow it with
`--site <id>` and `--state <state>` (a state's name in any case, such as `blocked` or `RUNNING`; anything else is an
error that lists the valid names).

## 4. Read the result

A task's result is a JSON object. The table doesn't show it; read it with `-o json` (or `-o yaml`):

```sh
ctl admin tasks get <task-id> --account k3x9q -o json | jq .task.result
```

`null` means the kind produced no result (`noop` never does). Results never carry secrets: a kind whose output is
secret keeps it in the customer's cluster and returns only what's safe to send.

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

For `noop`, `ctl admin tasks get` should reach `SUCCEEDED` within a heartbeat interval or two of the site picking it
up. The customer can see the same task as an account user with `ctl tasks get <task-id>` or `ctl tasks list`, and on
their cluster as a `Task` (`kubectl -n <task namespace> get tasks`).

## Troubleshooting

- **`BLOCKED`:** see the reasons in step 3.
- **`PENDING` for a long time:** the site isn't heartbeating, or its operator can't reach the data plane. Check the
  `Site`'s `Ready` condition on their cluster.
- **`FAILED`:** the `REASON` explains. An operator that refuses a task names the rule it broke (an image outside
  `allowedImages`, or a manifest the operator won't run) or the permission its task ServiceAccount lacks; the customer
  fixes their RBAC or allowlist and you create a new task. Two reasons are different:
  - `site stopped reporting`: the site went 24 hours without reporting on an `ACCEPTED` or `RUNNING` task. Its operator
    or cluster is down; the Job may still have run.
  - `invalid result`: the reason ends with this (a failed Job gives `<message>; invalid result`) when the Job's result
    wasn't one the control plane accepts (a JSON object of at most 256 KiB, with numbers that fit a float64, nested at
    most 64 levels). The operator reports the task `FAILED` with no result.
- **`EXPIRED`:** no site accepted the task within 7 days. Fix why it was `BLOCKED` or `PENDING` and create a new one.
- **`Ended` on the cluster:** a `Task` whose phase is `Ended` there means the control plane already finished the task
  (it was cancelled, expired, or failed on its side), so the operator stopped reporting it. It isn't an error on the
  cluster; look at the task in `ctl admin tasks get` for the outcome.
- **`PermissionDenied` from `ctl admin tasks`:** your context isn't a global admin's.
