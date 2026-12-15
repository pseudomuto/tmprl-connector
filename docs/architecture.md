# Architecture

What runs where, and what talks to what, for the two people who deploy tmprl-connector (see
[the playbooks](playbooks/README.md)):

- the **platform admin**, who installs the control plane and data plane from `charts/tmprl-connector-api` and supplies
  what they depend on;
- each **customer**, who installs the operator from `charts/tmprl-connector` in their site's cluster.

The ports below are the charts' defaults. The diagram doesn't yet show the managed Temporal clusters (the server
services, Web UI, and schema Job in the Components table); it still needs the same change.

![Architecture](architecture.excalidraw.svg)

The diagram is an SVG with its Excalidraw scene embedded. To change it, open it in
[excalidraw.com](https://excalidraw.com) or the VS Code Excalidraw extension, edit, and save it again as
`.excalidraw.svg` with the scene embedded. Never edit the SVG by hand. [AGENTS.md](../AGENTS.md#architecture-diagram)
says when it has to change.

## Components we ship

The charts install these.

| Component                                                              | Runs in                                    | Chart                                            | Listens on                                                                                                                        |
| ---------------------------------------------------------------------- | ------------------------------------------ | ------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------- |
| Control plane API                                                      | Platform                                   | `tmprl-connector-api`                            | gRPC 8443 (`controlplane.service.port`), auth HTTPS 8444 (`controlplane.auth.port`), health HTTP 8081 (`controlplane.healthPort`) |
| Control plane worker                                                   | Platform                                   | `tmprl-connector-api`                            | health HTTP 8082 (`controlplane.worker.healthPort`)                                                                               |
| Migrate Job                                                            | Platform, on install and upgrade           | `tmprl-connector-api`                            | nothing                                                                                                                           |
| Bootstrap Job                                                          | Platform, on install and upgrade           | `tmprl-connector-api`                            | nothing                                                                                                                           |
| Data plane API                                                         | Platform                                   | `tmprl-connector-api`                            | gRPC 9443 (`dataplane.service.port`), health HTTP 9081 (`dataplane.healthPort`)                                                   |
| Operator                                                               | Each site's cluster, its own namespace     | `tmprl-connector`                                | metrics 8080 (`metrics.port`), probes 8081 (`probes.port`)                                                                        |
| Task Jobs                                                              | Each site's cluster, the task namespace    | created by the operator                          | nothing                                                                                                                           |
| Site health monitor                                                    | Each site's cluster, the monitor namespace | `tmprl-connector`, with `monitor.enabled`        | metrics 8080 (`metrics.port`), probes 8081 (`probes.port`)                                                                        |
| Managed Temporal server services (frontend, history, matching, worker) | Each site's cluster, a managed namespace   | created by the operator from a `TemporalCluster` | frontend gRPC 7233 and HTTP 7243, membership 6933 to 6939, history 7234, matching 7235, worker 7239, metrics 9090                 |
| Managed Temporal Web UI                                                | Each site's cluster, a managed namespace   | created by the operator from a `TemporalCluster` | HTTP 8080                                                                                                                         |
| Managed Temporal schema Job                                            | Each site's cluster, a managed namespace   | created by the operator from a `TemporalCluster` | nothing                                                                                                                           |

## What you supply

The charts don't install or manage these, except the namespaces the operator chart creates (noted in their rows); the
person in the "Supplied by" column provides them before installing.

| What                                      | Supplied by                     | Runs in                                    | Notes                                                                                                                                                                                                                                                                     |
| ----------------------------------------- | ------------------------------- | ------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Dex                                       | platform admin                  | Platform, its own release from Dex's chart | HTTPS 5554, gRPC 5557, telemetry 5558; v2.46.1 or later; no ingress                                                                                                                                                                                                       |
| Dex's NetworkPolicy                       | platform admin                  | Dex's namespace                            | required; see `playbooks/admin/dex-networkpolicy.example.yaml`                                                                                                                                                                                                            |
| Control plane Postgres                    | platform admin                  | anywhere the control plane can reach       | 5432                                                                                                                                                                                                                                                                      |
| Dex Postgres                              | platform admin                  | anywhere Dex can reach                     | 5432; a separate database and role                                                                                                                                                                                                                                        |
| Platform Temporal                         | platform admin                  | self-hosted or Temporal Cloud              | frontend, e.g. 7233, and a namespace                                                                                                                                                                                                                                      |
| PKI and the platform's Secrets            | platform admin                  | the API release's and Dex's namespaces     | see [Trust material the platform holds](#trust-material-the-platform-holds)                                                                                                                                                                                               |
| The platform's upstream identity provider | platform admin                  | anywhere                                   | an OIDC issuer and an OAuth client for Dex                                                                                                                                                                                                                                |
| The account's upstream identity providers | customer                        | anywhere                                   | registered through the control plane's API; the platform admin registers the first one                                                                                                                                                                                    |
| The operator's namespace and site Secret  | customer                        | site's cluster                             | the site's certificate and key, issued with `ctl sites issue-certificate`                                                                                                                                                                                                 |
| Task ServiceAccount                       | customer                        | site's cluster, the task namespace         | the chart creates the namespace (`tasks.namespace`, default `tmprl-controller-tasks`, Pod Security `restricted`) unless `createNamespaces=false`; never the operator's namespace; the customer creates the ServiceAccount and its RBAC                                    |
| Monitor namespace                         | chart                           | site's cluster                             | `monitor.namespace`, default `tmprl-controller-monitoring`, created unless `createNamespaces=false`; never the operator's or the task namespace; the operator copies each monitored Site's Temporal credentials there (`site-<name>-temporal`)                            |
| Managed namespaces                        | customer chooses, chart creates | site's cluster                             | `temporal.managedNamespaces`, passed to the operator as `--managed-namespaces`; kept on `helm uninstall`; never the operator's, task, or monitor namespace; a Site uses one through `spec.clusters` ([ADR-0016](adr/0016-managed-temporal-clusters-are-desired-state.md)) |
| The site's Temporal and Prometheus        | customer                        | site's cluster or anywhere it can reach    | optional; for task kinds that need Temporal access and for Sites with `spec.monitoring`, with their credentials Secret                                                                                                                                                    |

## Connections

| From                                              | To                                     | Auth                                                                                            | ADR                                                                                                                       |
| ------------------------------------------------- | -------------------------------------- | ----------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `ctl`                                             | Control plane                          | Dex-issued OIDC bearer token                                                                    | [0002](adr/0002-one-principal-kind-per-plane.md)                                                                          |
| Browser, `ctl login`                              | Control plane auth                     | none (discovery and allowlisted Dex login paths)                                                | [0013](adr/0013-login-through-the-control-plane.md)                                                                       |
| Control plane auth                                | Dex web                                | none                                                                                            | [0013](adr/0013-login-through-the-control-plane.md)                                                                       |
| Control plane                                     | Dex web                                | none (discovery and keys only)                                                                  | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Control plane, Bootstrap Job                      | Dex gRPC API                           | client cert from the CA dedicated to Dex's API                                                  | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Dex                                               | Upstream identity providers            | each connector's OAuth client                                                                   | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Dex                                               | Dex Postgres                           | password                                                                                        |                                                                                                                           |
| Control plane, worker, Migrate Job, Bootstrap Job | Control plane Postgres                 | URL                                                                                             | [0009](adr/0009-postgres-is-every-activitys-authority.md)                                                                 |
| Control plane, worker                             | Platform Temporal                      | none, TLS, mTLS, or an API key                                                                  | [0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)                                                     |
| Data plane                                        | Platform Temporal                      | none, TLS, mTLS, or an API key                                                                  | [0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)                                                     |
| Operator                                          | Data plane                             | the Site's client certificate (leaf, issuing CA)                                                | [0006](adr/0006-site-identity-lives-in-the-leaf-certificate.md), [0007](adr/0007-unary-heartbeats-carry-task-delivery.md) |
| Proxied site clients                              | Data plane                             | site assertion (bearer JWT signed by the leaf's key), when `dataplane.assertionAudience` is set | [0006](adr/0006-site-identity-lives-in-the-leaf-certificate.md)                                                           |
| Gated task containers                             | The site's own Temporal and Prometheus | the site's Temporal and Prometheus credentials, if any                                          | [0012](adr/0012-task-temporal-access-needs-both-sides.md)                                                                 |
| Site health monitor                               | The site's own Temporal and Prometheus | the operator's copy of the site's Temporal and Prometheus credentials, if any                   | [0015](adr/0015-site-health-rides-the-heartbeat.md)                                                                       |

The control plane and data plane never connect to each other: everything between them goes through the platform's
Temporal ([ADR-0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)). Dex has no ingress; only the
control plane reaches it, and its NetworkPolicy (`docs/playbooks/admin/dex-networkpolicy.example.yaml`) enforces that.
The health and probe ports are plain HTTP for kubelet and load balancers only.

Managed Temporal clusters are reached only inside the site's cluster: every Service the operator creates is ClusterIP or
headless, and each cluster talks to the customer's database (the Secret named in its spec). The operator reaches none of
them over the network; it only builds their objects through the Kubernetes API. The ports in the Components table are
the managed cluster's pod and Service ports.

Calls to each cluster's Kubernetes API are left out: the operator watching `Site`s, `Task`s, and `TemporalCluster`s,
creating Jobs and `SubjectAccessReview`s, creating each managed cluster's Deployments, Services, ConfigMaps, and TLS
Secrets, and copying Secrets (into the task namespace for tasks, and into the monitor namespace for the site health
monitor), and tasks writing their result Secrets. They stay inside a cluster and need no ports or credentials beyond the
charts' RBAC.

## Trust material the platform holds

| What                      | Chart value                                                                                     | Mounted by                |
| ------------------------- | ----------------------------------------------------------------------------------------------- | ------------------------- |
| Issuing CA (cert and key) | `issuingCA.secretName`, optional; without it neither plane serves `IssueCertificate` or `Renew` | control plane, data plane |
| Root CA bundle            | `dataplane.clientCA.secretName`                                                                 | data plane                |
| Denylist (a ConfigMap)    | rendered from `denylist.entries`, or your own `denylist.existingConfigMap`                      | control plane, data plane |
| Serving certificates      | `controlplane.tls.secretName`, `dataplane.tls.secretName`                                       | their plane               |

The worker gets only its config, the database URL, and Temporal's Secrets: never the issuing CA, Dex's API client
certificate, or serving TLS material.
