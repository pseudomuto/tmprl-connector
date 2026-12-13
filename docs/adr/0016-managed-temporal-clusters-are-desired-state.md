# 16. Managed Temporal clusters are desired state that the operator gates

- Status: Proposed
- Date: 2026-12-13

## Context

The control plane is becoming a control plane for connected clusters ("sites"), not only a migration helper. The first
workload it manages is Temporal itself: an account's admins want to create, upgrade, and scale Temporal clusters on
their sites from the control plane, and have each one monitored from the moment it exists. Temporal Proxy and s2s-proxy
are expected to follow the same model.

Tasks ([ADR-0011](0011-tasks-are-operator-gated-jobs.md)) are one-shot Jobs. They can't keep a cluster at a version or
scale, and a task that rotated a cluster's certificates would need `get` on the Secret holding its CA key, which task
ServiceAccounts must never have. The site's cluster still doesn't fully trust the control plane, so whatever the control
plane asks for must stay inside limits the site sets.

## Decision

- **Desired state.** The control plane records each managed cluster (`sites/<id>/clusters/<name>`: version, replicas per
  service, the site's database Secret name) in Postgres. The heartbeat response carries the specs, like task delivery
  ([ADR-0007](0007-unary-heartbeats-carry-task-delivery.md)); the heartbeat request carries each cluster's observed
  state and health back.
- **Account admins are the authority**, through a tenant-scoped service that takes the account from the caller's tenant.
  Global admins act on any account through `siteadmin`.
- **The operator builds everything in Go.** It writes a namespaced `TemporalCluster` and builds the cluster's
  Deployments, Services, config, schema Job, monitor, and Web UI as typed objects, each checked against the Site's
  limits before it reaches the API server.
- **The site sets the gate.** The chart lists the namespaces managed clusters may live in
  (`temporal.managedNamespaces`), creates them with `helm.sh/resource-policy: keep`, and gives the operator Roles there,
  never a ClusterRole. A Site opts in with `spec.clusters`: which of those namespaces it may use (each belongs to the
  oldest Site listing it), which images are allowed, and replica caps per service. Requests outside them are refused and
  reported.
- **One CA per cluster**, generated and held by the operator in the cluster's namespace. The operator issues and rotates
  the server, internode, monitor, UI, and worker client certificates. None leave the site's cluster.
- **Losing authority freezes, never deletes.** When a cluster drops out of the heartbeat response, its namespace leaves
  the Site's limits, or the Site goes away, the operator stops changing it and leaves it running. Nothing a cluster runs
  on has an owner reference leading to the Site.
- **Upgrades** go to a newer patch in the same minor or exactly one minor ahead; anything else is refused. Persistence
  is the customer's database.

`AGENTS.md` has the detailed rules.

## Alternatives considered

- **Rendering Temporal's official Helm chart in the operator.** Upstream maintains the manifests, but the Helm SDK is a
  large dependency, the output is untyped and hard to hold to the site's limits, and the chart's schema hooks don't fit
  an upgrade we step through ourselves.
- **Installing the community Temporal operator and creating its resources.** The least code, but it needs cluster-wide
  permissions and its own CRDs, usually cert-manager (which conflicts with our CA), and a third party's release
  schedule, and we'd still need our own limits on top.
- **A task kind per operation** (install, upgrade, rotate). Tasks can't hold a cluster at a desired state, and rotating
  certificates would need task access to the CA key.

## Consequences

- The operator gains write access in the managed namespaces, which the customer chooses through the chart.
- The chart now creates its namespaces, so tasks and the site health monitor are on by default; installs that created
  those namespaces by hand set `createNamespaces=false` before upgrading.
- We track Temporal's server config across the versions we support, instead of upstream's chart doing it.
- A deleted Site leaves its clusters running unmanaged, so the control plane refuses to delete a site that still has
  clusters.
- It doesn't supersede ADR-0011: tasks are unchanged. Running tasks in a managed namespace would need its own ADR.
