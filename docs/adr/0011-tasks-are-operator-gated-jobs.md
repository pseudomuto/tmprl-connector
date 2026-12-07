# 11. Tasks are generated Jobs that the operator gates

- Status: Accepted
- Date: 2026-12-02

Recorded after the fact from the site tasks design of 2026-12-02.

## Context

The platform team needs to run jobs inside a customer's cluster (collect details about its Temporal deployment,
probe the network, generate certificates for a migration) without asking the customer to run things by hand. The
customer's cluster doesn't fully trust the control plane, so whatever the control plane sends must not be able to
take over the cluster.

## Decision

- **A task is a constrained Job.** The control plane generates a Job manifest from a known task kind (Go code in
  `controlplane/internal/tasks`, images from its config). Global admins create and cancel tasks; every user of the
  account can read them.
- **The operator gates every manifest** through `tasks.BuildJob`: every image must be in the Site's
  `spec.tasks.allowedImages`, pinned by digest, and host namespaces, node-level and credential-bearing volumes,
  privileged containers, privilege escalation, and added capabilities are refused. The operator sets the namespace,
  name, labels, owner, and ServiceAccount itself, whatever the manifest says.
- **Preconditions are permissions.** Each kind declares what it needs, and the operator checks each with a
  `SubjectAccessReview` against the task ServiceAccount before creating the Job. The operator never grants them; the
  customer does.
- **Tasks run in one task namespace per operator** (the chart's `tasks.namespace`), never the operator's own
  namespace, where the site credentials live. The operator's access there is a Role, never a ClusterRole.
- **The control plane knows the allowlist up front.** The operator reports it on every heartbeat, and a task needing
  an image the site doesn't allow waits `BLOCKED`, naming the image. The operator re-checks anyway.
- Results that are secret stay in the cluster; only shareable results come back.

`AGENTS.md`'s security invariants have the full gate.

## Alternatives considered

- **Typed task kinds, with the operator building the Job itself.** The tightest trust, but every new kind would need
  an operator release in every customer's cluster.
- **Arbitrary manifests.** Whoever can write the row would own every site's cluster.
- **A task namespace per Site (`Site.spec.tasks.namespace`).** The operator would need Secret and Job access in any
  namespace, effectively cluster-wide.
- **A namespaced `Site` with tasks in its namespace.** Fixes owner references, but still needs access listed per
  namespace, and puts tasks next to the site's credentials.

## Consequences

- New kinds ship as new images; the customer controls the blast radius with the allowlist and the task
  ServiceAccount's RBAC.
- Customers have to create the task namespace, ServiceAccount, and RBAC, and allow each image by digest.
- A task's ServiceAccount (the Site's `spec.tasks.serviceAccountName`) needs `update` on Secrets in the task
  namespace to write its result, and every `Site` in the cluster shares that namespace, so tasks of different Sites
  can affect each other's results. It must never get `get` or `list` on Secrets, which would read the Temporal
  credentials copies.
- Pod Security `restricted` on the task namespace is a second layer, not a substitute for the gate.
