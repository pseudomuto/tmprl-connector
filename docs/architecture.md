# Architecture

What runs where, and what talks to what, for whoever deploys tmprl-connector. The platform side (the control plane, the
data plane, and what they depend on) comes from `charts/tmprl-connector-api` plus Dex's own chart. Each site runs the
operator from `charts/tmprl-connector` in its own cluster. The ports below are the charts' defaults.

![Architecture](architecture.excalidraw.svg)

The diagram is an SVG with its Excalidraw scene embedded. To change it, open it in
[excalidraw.com](https://excalidraw.com) or the VS Code Excalidraw extension, edit, and save it again as
`.excalidraw.svg` with the scene embedded. Never edit the SVG by hand. [AGENTS.md](../AGENTS.md#architecture-diagram)
says when it has to change.

## Components

| Component              | Runs in                                 | Chart                   | Listens on                                                                                                                        |
| ---------------------- | --------------------------------------- | ----------------------- | --------------------------------------------------------------------------------------------------------------------------------- |
| Control plane          | Platform                                | `tmprl-connector-api`   | gRPC 9443 (`controlplane.service.port`), auth HTTPS 8444 (`controlplane.auth.port`), health HTTP 9081 (`controlplane.healthPort`) |
| Control plane worker   | Platform                                | `tmprl-connector-api`   | health HTTP 8082 (`controlplane.worker.healthPort`)                                                                               |
| Migrate Job            | Platform, on install and upgrade        | `tmprl-connector-api`   | nothing                                                                                                                           |
| Bootstrap Job          | Platform, on install and upgrade        | `tmprl-connector-api`   | nothing                                                                                                                           |
| Data plane             | Platform                                | `tmprl-connector-api`   | gRPC 8443 (`dataplane.service.port`), health HTTP 8081 (`dataplane.healthPort`)                                                   |
| Dex                    | Platform, its own release               | `dex/dex`               | HTTPS 5554, gRPC 5557, telemetry 5558                                                                                             |
| Control plane Postgres | Yours                                   | none                    | 5432                                                                                                                              |
| Dex Postgres           | Yours, separate database and role       | none                    | 5432                                                                                                                              |
| Platform Temporal      | Self-hosted or Temporal Cloud           | none                    | frontend, e.g. 7233                                                                                                               |
| Operator               | Each site's cluster, its own namespace  | `tmprl-connector`       | metrics 8080 (`metrics.port`), probes 8081 (`probes.port`)                                                                        |
| Task Jobs              | Each site's cluster, the task namespace | created by the operator | nothing                                                                                                                           |

## Connections

| From                               | To                                     | Port                      | Protocol            | Auth                                                                                            | Credentials                                                                                                | ADR                                                                                                                       |
| ---------------------------------- | -------------------------------------- | ------------------------- | ------------------- | ----------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `ctl`                              | Control plane                          | 9443                      | gRPC over TLS       | Dex-issued OIDC bearer token                                                                    | serving cert: `controlplane.tls.secretName`                                                                | [0002](adr/0002-one-principal-kind-per-plane.md)                                                                          |
| Browser, `ctl login`               | Control plane auth                     | 8444                      | HTTPS               | none (discovery and allowlisted Dex login paths)                                                | `controlplane.auth.tls.secretName`, publicly trusted                                                       | [0013](adr/0013-login-through-the-control-plane.md)                                                                       |
| Control plane auth                 | Dex web                                | 5554                      | HTTPS reverse proxy | none                                                                                            | trusts `controlplane.oidc.ca.secretName` if Dex's cert isn't public                                        | [0013](adr/0013-login-through-the-control-plane.md)                                                                       |
| Control plane                      | Dex web                                | 5554                      | HTTPS               | none (discovery and keys only)                                                                  | as above                                                                                                   | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Control plane, Bootstrap Job       | Dex gRPC API                           | 5557                      | gRPC over mTLS      | client cert from the CA dedicated to Dex's API                                                  | `controlplane.dex.apiClient.secretName`                                                                    | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Dex                                | Upstream identity providers            | 443                       | HTTPS (OIDC)        | each connector's OAuth client                                                                   | stored in Dex; the platform's from `controlplane.bootstrap.platform.clientSecret.secretName`               | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Dex                                | Dex Postgres                           | 5432                      | Postgres            | password                                                                                        | `dex-database` (Dex's namespace)                                                                           |                                                                                                                           |
| Control plane, worker, Migrate Job | Control plane Postgres                 | 5432                      | Postgres            | URL                                                                                             | `controlplane.database.secretName`                                                                         | [0009](adr/0009-postgres-is-every-activitys-authority.md)                                                                 |
| Control plane                      | Platform Temporal                      | 7233                      | gRPC                | optional mTLS or API key                                                                        | `temporal.tls.secretName`, `temporal.apiKey.secretName`                                                    | [0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)                                                     |
| Worker                             | Platform Temporal                      | 7233                      | gRPC                | as above                                                                                        | as above                                                                                                   | [0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)                                                     |
| Data plane                         | Platform Temporal                      | 7233                      | gRPC                | as above, or its own `dataplane.temporal` block                                                 | as above                                                                                                   | [0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)                                                     |
| Operator                           | Data plane                             | 8443                      | gRPC over mTLS      | the Site's client certificate (leaf, issuing CA)                                                | the Site's `credentialsSecretName`; trusts `dataplane.ca.secretName` if the data plane's cert isn't public | [0006](adr/0006-site-identity-lives-in-the-leaf-certificate.md), [0007](adr/0007-unary-heartbeats-carry-task-delivery.md) |
| Proxied site clients               | Data plane                             | 8443                      | gRPC over TLS       | site assertion (bearer JWT signed by the leaf's key), when `dataplane.assertionAudience` is set | same certificate                                                                                           | [0006](adr/0006-site-identity-lives-in-the-leaf-certificate.md)                                                           |
| Gated task containers              | The site's own Temporal and Prometheus | from `Site.spec.temporal` | gRPC, HTTPS         | the site's Temporal credentials                                                                 | copied from `Site.spec.temporal.credentialsSecretName` into `task-<id>-temporal` for the task's run        | [0012](adr/0012-task-temporal-access-needs-both-sides.md)                                                                 |

The control plane and data plane never connect to each other: everything between them goes through the platform's
Temporal ([ADR-0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)). Dex has no ingress; only the
control plane reaches it, and its NetworkPolicy (`docs/playbooks/admin/dex-networkpolicy.example.yaml`) enforces that.
The health and probe ports are plain HTTP for kubelet and load balancers only.

## Secrets the platform holds

| Secret                    | Chart value                                               | Mounted by                |
| ------------------------- | --------------------------------------------------------- | ------------------------- |
| Issuing CA (cert and key) | `issuingCA.secretName`                                    | control plane, data plane |
| Root CA bundle            | `dataplane.clientCA.secretName`                           | data plane                |
| Denylist                  | chart-managed ConfigMap                                   | control plane, data plane |
| Serving certificates      | `controlplane.tls.secretName`, `dataplane.tls.secretName` | their plane               |

The worker gets only its config, the database URL, and Temporal's Secrets: never the issuing CA, Dex's API client
certificate, or serving TLS material.
