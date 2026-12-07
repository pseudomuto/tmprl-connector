# 12. A task's Temporal access needs both the kind and the site to agree

- Status: Accepted
- Date: 2026-12-04

Recorded after the fact from the get-site-details design of 2026-12-04.

## Context

`get-site-details`, the first real task kind, sizes a customer's self-hosted Temporal cluster for a move to Temporal
Cloud, so it needs to connect to that cluster, and optionally to its Prometheus, with the customer's credentials.
Those credentials are the customer's, the control plane isn't fully trusted (see
[ADR-0011](0011-tasks-are-operator-gated-jobs.md)), and results go to every user of the account.

## Decision

- **Both sides must agree.** A kind asks for access (`TemporalAccess()`, delivered as the `Task`'s
  `spec.temporalAccess`). The site decides: `Site.spec.temporal` holds the connection settings and its own
  `allowedImages` (within `spec.tasks.allowedImages`). Only a container whose image is exactly in that list gets the
  connection settings and credentials. Without `spec.temporal`, the site shares access with no task.
- **A per-task copy, mounted by the operator.** The operator copies only the recognized keys from the site's
  credentials Secret into `task-<id>-temporal` in the task namespace, owned by the `Task`, and mounts it itself into
  gated containers. Manifests still can't declare Secret volumes, and the task's ServiceAccount needs no Secret read
  access.
- **The copy is short-lived.** The operator deletes it as soon as the Job is deleted, missing, or finished, before
  any report, and never re-copies it.
- **The operator owns a gated container's environment.** A manifest can't set env, mounts, commands, or anything
  else that would redirect or intercept where the credentials go; `AGENTS.md` lists the full set.
- The operator never connects to Temporal itself; it only passes access on.

## Alternatives considered

- **Kinds' access decided by the control plane alone.** A compromised or buggy control plane could hand the
  credentials to any image, such as `noop`'s or an extra container's.
- **The task reads the Secret through the API.** Its ServiceAccount would need Secret read access; with an
  operator-made copy the operator mounts itself, it needs none, and no other task can mount the copy, since manifests
  can't declare Secret volumes.

## Consequences

- A customer opts in per site and per image, and can see exactly which images may use their credentials.
- Credentials never appear in results, logs, specs, conditions, or events, and don't outlive the Job.
- The manifest gate for gated containers is strict, so kinds needing access pass their parameters as args.
- A task binary using access must ignore proxy settings and take its connection targets only from the operator's
  env.
