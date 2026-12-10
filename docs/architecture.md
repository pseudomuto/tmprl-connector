# Architecture

What runs where, and what talks to what, for the two people who deploy tmprl-connector (see
[the playbooks](playbooks/README.md)):

- the **platform admin**, who installs the control plane and data plane from `charts/tmprl-connector-api` and supplies
  what they depend on;
- each **customer**, who installs the operator from `charts/tmprl-connector` in their site's cluster.

The ports below are the charts' defaults.

![Architecture](architecture.excalidraw.svg)

The diagram is an SVG with its Excalidraw scene embedded. To change it, open it in
[excalidraw.com](https://excalidraw.com) or the VS Code Excalidraw extension, edit, and save it again as
`.excalidraw.svg` with the scene embedded. Never edit the SVG by hand. [AGENTS.md](../AGENTS.md#architecture-diagram)
says when it has to change.

## Components we ship

The charts install these.

| Component            | Runs in                                 | Chart                   | Listens on                                                                                                                        |
| -------------------- | --------------------------------------- | ----------------------- | --------------------------------------------------------------------------------------------------------------------------------- |
| Control plane        | Platform                                | `tmprl-connector-api`   | gRPC 8443 (`controlplane.service.port`), auth HTTPS 8444 (`controlplane.auth.port`), health HTTP 8081 (`controlplane.healthPort`) |
| Control plane worker | Platform                                | `tmprl-connector-api`   | health HTTP 8082 (`controlplane.worker.healthPort`)                                                                               |
| Migrate Job          | Platform, on install and upgrade        | `tmprl-connector-api`   | nothing                                                                                                                           |
| Bootstrap Job        | Platform, on install and upgrade        | `tmprl-connector-api`   | nothing                                                                                                                           |
| Data plane           | Platform                                | `tmprl-connector-api`   | gRPC 9443 (`dataplane.service.port`), health HTTP 9081 (`dataplane.healthPort`)                                                   |
| Operator             | Each site's cluster, its own namespace  | `tmprl-connector`       | metrics 8080 (`metrics.port`), probes 8081 (`probes.port`)                                                                        |
| Task Jobs            | Each site's cluster, the task namespace | created by the operator | nothing                                                                                                                           |

## What you supply

The charts don't install or manage these; the person in the "Supplied by" column provides them before installing.

| What                                      | Supplied by    | Runs in                                    | Notes                                                                                  |
| ----------------------------------------- | -------------- | ------------------------------------------ | -------------------------------------------------------------------------------------- |
| Dex                                       | platform admin | Platform, its own release from Dex's chart | HTTPS 5554, gRPC 5557, telemetry 5558; v2.46.1 or later; no ingress                    |
| Dex's NetworkPolicy                       | platform admin | Dex's namespace                            | required; see `playbooks/admin/dex-networkpolicy.example.yaml`                         |
| Control plane Postgres                    | platform admin | anywhere the control plane can reach       | 5432                                                                                   |
| Dex Postgres                              | platform admin | anywhere Dex can reach                     | 5432; a separate database and role                                                     |
| Platform Temporal                         | platform admin | self-hosted or Temporal Cloud              | frontend, e.g. 7233, and a namespace                                                   |
| PKI and the platform's Secrets            | platform admin | the API release's and Dex's namespaces     | see [Trust material the platform holds](#trust-material-the-platform-holds)            |
| The platform's upstream identity provider | platform admin | anywhere                                   | an OIDC issuer and an OAuth client for Dex                                             |
| The account's upstream identity providers | customer       | anywhere                                   | registered through the control plane's API; the platform admin registers the first one |
| The operator's namespace and site Secret  | customer       | site's cluster                             | the site's certificate and key, issued with `ctl sites issue-certificate`              |
| Task namespace and task ServiceAccount    | customer       | site's cluster                             | Pod Security `restricted`; never the operator's namespace; only if tasks are on        |
| The site's Temporal and Prometheus        | customer       | site's cluster or anywhere it can reach    | optional; only for task kinds that need Temporal access, with their credentials Secret |

## Connections

| From                                              | To                                     | Port                           | Protocol                                                   | Auth                                                                                            | Credentials                                                                                                                     | ADR                                                                                                                       |
| ------------------------------------------------- | -------------------------------------- | ------------------------------ | ---------------------------------------------------------- | ----------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `ctl`                                             | Control plane                          | 8443                           | gRPC over TLS                                              | Dex-issued OIDC bearer token                                                                    | serving cert: `controlplane.tls.secretName`                                                                                     | [0002](adr/0002-one-principal-kind-per-plane.md)                                                                          |
| Browser, `ctl login`                              | Control plane auth                     | 8444                           | HTTPS                                                      | none (discovery and allowlisted Dex login paths)                                                | `controlplane.auth.tls.secretName`, publicly trusted                                                                            | [0013](adr/0013-login-through-the-control-plane.md)                                                                       |
| Control plane auth                                | Dex web                                | 5554                           | HTTPS reverse proxy                                        | none                                                                                            | trusts `controlplane.oidc.ca.secretName` if Dex's cert isn't public                                                             | [0013](adr/0013-login-through-the-control-plane.md)                                                                       |
| Control plane                                     | Dex web                                | 5554                           | HTTPS                                                      | none (discovery and keys only)                                                                  | as above                                                                                                                        | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Control plane, Bootstrap Job                      | Dex gRPC API                           | 5557                           | gRPC over mTLS                                             | client cert from the CA dedicated to Dex's API                                                  | `controlplane.dex.apiClient.secretName`                                                                                         | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Dex                                               | Upstream identity providers            | the issuer URL's, usually 443  | HTTPS (OIDC)                                               | each connector's OAuth client                                                                   | stored in Dex; the platform's from `controlplane.bootstrap.platform.clientSecret.secretName`                                    | [0003](adr/0003-dex-is-the-identity-broker.md)                                                                            |
| Dex                                               | Dex Postgres                           | 5432                           | Postgres                                                   | password                                                                                        | `dex-database` (Dex's namespace)                                                                                                |                                                                                                                           |
| Control plane, worker, Migrate Job, Bootstrap Job | Control plane Postgres                 | 5432                           | Postgres                                                   | URL                                                                                             | `controlplane.database.secretName`                                                                                              | [0009](adr/0009-postgres-is-every-activitys-authority.md)                                                                 |
| Control plane, worker                             | Platform Temporal                      | `temporal.hostPort`, e.g. 7233 | gRPC                                                       | none, TLS, mTLS, or an API key                                                                  | `controlplane.temporal` if set, else the top-level `temporal` block (`tls.secretName`, `apiKey.secretName`)                     | [0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)                                                     |
| Data plane                                        | Platform Temporal                      | `temporal.hostPort`, e.g. 7233 | gRPC                                                       | none, TLS, mTLS, or an API key                                                                  | `dataplane.temporal` if set, else the top-level `temporal` block                                                                | [0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)                                                     |
| Operator                                          | Data plane                             | 9443                           | gRPC over mTLS                                             | the Site's client certificate (leaf, issuing CA)                                                | the Site's `credentialsSecretName`; trusts the operator chart's `dataplane.ca.secretName` if the data plane's cert isn't public | [0006](adr/0006-site-identity-lives-in-the-leaf-certificate.md), [0007](adr/0007-unary-heartbeats-carry-task-delivery.md) |
| Proxied site clients                              | Data plane                             | 9443                           | gRPC over TLS                                              | site assertion (bearer JWT signed by the leaf's key), when `dataplane.assertionAudience` is set | same certificate                                                                                                                | [0006](adr/0006-site-identity-lives-in-the-leaf-certificate.md)                                                           |
| Gated task containers                             | The site's own Temporal and Prometheus | from `Site.spec.temporal`      | gRPC (TLS when `tls` is set); HTTP or HTTPS for Prometheus | the site's Temporal and Prometheus credentials, if any                                          | copied from `Site.spec.temporal.credentialsSecretName` into `task-<id>-temporal` for the task's run                             | [0012](adr/0012-task-temporal-access-needs-both-sides.md)                                                                 |

The control plane and data plane never connect to each other: everything between them goes through the platform's
Temporal ([ADR-0008](adr/0008-data-plane-reaches-control-plane-through-temporal.md)). Dex has no ingress; only the
control plane reaches it, and its NetworkPolicy (`docs/playbooks/admin/dex-networkpolicy.example.yaml`) enforces that.
The health and probe ports are plain HTTP for kubelet and load balancers only.

Calls to each cluster's Kubernetes API are left out: the operator watching `Site`s and `Task`s, creating Jobs and
`SubjectAccessReview`s, and copying Secrets, and tasks writing their result Secrets. They stay inside a cluster and need
no ports or credentials beyond the charts' RBAC.

## Trust material the platform holds

| What                      | Chart value                                                                                     | Mounted by                |
| ------------------------- | ----------------------------------------------------------------------------------------------- | ------------------------- |
| Issuing CA (cert and key) | `issuingCA.secretName`, optional; without it neither plane serves `IssueCertificate` or `Renew` | control plane, data plane |
| Root CA bundle            | `dataplane.clientCA.secretName`                                                                 | data plane                |
| Denylist (a ConfigMap)    | rendered from `denylist.entries`, or your own `denylist.existingConfigMap`                      | control plane, data plane |
| Serving certificates      | `controlplane.tls.secretName`, `dataplane.tls.secretName`                                       | their plane               |

The worker gets only its config, the database URL, and Temporal's Secrets: never the issuing CA, Dex's API client
certificate, or serving TLS material.
