# Agent guide

Guidance for coding agents working in this repo. Read `.github/CONTRIBUTING.md` first: it covers setup, every `dev`
command, the project layout, and which files are generated. This file only adds what an agent needs on top of that.

## What this is

A Kubernetes operator (`operator/`) plus two multi-tenant gRPC API servers built on `internal/server`:

- the control plane (`controlplane/`), which users call with OIDC bearer tokens to manage accounts and issue sites'
  first certificates;
- the data plane (`dataplane/`), which sites (through the operator in each site's cluster) call with their client
  certificates (over mTLS or as signed assertions) to send heartbeats (whose responses deliver their tasks), report on
  those tasks, and renew their certificates.

Identity and trust live in `internal/identity`.

## Architecture decisions

`docs/adr/` records the big decisions and why we made them ([the README](docs/adr/README.md) has the rules and the
index). This file states the rules; the ADRs hold the reasoning.

- Before implementing, scan the index and read every accepted ADR whose areas your change touches, and any whose
  decision your change affects even outside those areas (a new link between the planes, say).
- If your change would contradict an accepted ADR, stop and flag it to the maintainer. Don't diverge silently; the way
  forward is a new ADR that supersedes it.
- If your change makes an architectural choice (the README's "When to write one" lists what counts), draft a `Proposed`
  ADR from `docs/adr/template.md` in the same change, add it to the index, and say so.
- Never edit an accepted ADR except its status lines.

## Architecture diagram

[`docs/architecture.md`](docs/architecture.md) and its diagram (`docs/architecture.excalidraw.svg`) show deployers what
runs where and what talks to what. Nothing checks them against the code, so they're only right if every change keeps
them right.

- Update the diagram and the page's tables in the same change when you add, remove, or rename a component, binary, or
  Job; add or remove a connection between components; change a listening port or its chart default; add, remove, or move
  a credential Secret or its chart value; change what a platform admin or customer must supply; or write an ADR that
  changes any of those.
- Check the page whenever a diff touches any of these, since they're where those changes show up: a template in
  `charts/*/templates/` (a workload, a container port, a volume from a Secret, or a flag naming another service); a
  `port`, `healthPort`, `nodePort`, `secretName`, `hostPort`, `address`, `grpcAddr`, `grpcAddress`, `webUrl`, or
  `publicUrl` value in either chart's `values.yaml`; a new binary under a `cmd/` directory;
  `docs/playbooks/admin/dex-networkpolicy.example.yaml`; or a new ADR in `docs/adr/`.
- Edit the diagram in Excalidraw (excalidraw.com or the VS Code extension) and save it as `.excalidraw.svg` with the
  scene embedded. Never hand-edit the SVG. If you can't open Excalidraw, update the page's tables and say in your
  summary that the diagram still needs the same change.

## Verifying a change

Use the `dev` tasks, not ad hoc commands, so you match CI:

| Step           | Command                                       | Notes                                                                                 |
| -------------- | --------------------------------------------- | ------------------------------------------------------------------------------------- |
| Format         | `dev fmt`                                     | runs `go fix`, `golangci-lint fmt`, `prettier --write`, and `markdownlint-cli2 --fix` |
| Lint           | `dev lint`                                    |                                                                                       |
| Lint Markdown  | `dev lint:md`                                 | `prettier --check` (paragraphs filled to 120 columns) and `markdownlint-cli2`         |
| Test           | `dev test` or `dev test ./internal/identity/` | runs with `-race`; sets up envtest                                                    |
| Generated code | `dev generate`                                | needed after changing protos, `api/` types, or `+kubebuilder` markers                 |
| Migrations     | `dev migrate:diff`, `dev migrate:check`       | needed after changing `controlplane/db/schema.sql`                                    |

- The control plane's tests need Docker: they run against Postgres in a container (`storetest`).
- Plain `go test` works for every package. The `operator/internal/reconciler` packages find the envtest binaries
  themselves but never download them, so a `finding envtest ... binaries` failure means they aren't installed yet: run
  `dev test` once.
- CI fails if `dev generate` produces a diff. Commit regenerated files with the change that caused them.
- Never hand-edit generated files (`*.pb.go`, `zz_generated.deepcopy.go`, CRDs, `operator/config/rbac/role.yaml`, chart
  copies, `controlplane/db/migrations/`, `controlplane/internal/store/internal/dbq/`). The full list is in
  `CONTRIBUTING.md`.

## Package boundaries

- `internal/identity` owns client trust and tenancy: the root CA bundle, the denylist (`Denylist`, which `TrustStore`
  composes), the Dex broker's registrations (which a `BrokerVerifier` loads from a `BrokerSource`, on the control plane
  `dex.NewSource`), reloading all three, and deriving the `Tenant` from a verified chain or bearer token. Its `doc.go`
  describes the model and how each plane wires it up.
- `internal/server` owns the gRPC server plumbing every API server shares: TLS, connection limits, the interceptor
  chain, `Policy` authorization, health and reflection, and the site `CertificateSigner`. It hosts no services and makes
  no trust decisions; a `Plane` supplies those. `servertest` has its test helpers.
- Each plane's directory is self-contained: `api/` holds its protos and generated code, `cmd/server` its binary, and
  `internal/api` its server. `controlplane/internal/api` and `dataplane/internal/api` each own their server's `Config`,
  `NewServer` (which builds its `server.Plane`), `policy`, and service implementations. They consume `identity` and
  `server` through their exported APIs and shouldn't reimplement any trust logic.
- `controlplane/internal/store` owns the control plane's records (accounts and their sites) in Postgres. Only the
  control plane talks to the database; the data plane gets control plane data only through Temporal
  ([ADR-0008](docs/adr/0008-data-plane-reaches-control-plane-through-temporal.md)), never a connection. Store methods
  return sentinel errors (`store.ErrNotFound`, ...) that handlers map to status codes; any other error is logged and
  returned as `Internal`, so database errors never reach callers. A single-statement change needs no transaction. A
  change that reads before it writes, or touches more than one row or table, runs in `Store.inTx`, and one that depends
  on a row's current state locks it first (`GetAccountForUpdate`, i.e. `SELECT ... FOR UPDATE`): under Postgres's
  default READ COMMITTED, anything else can act on a stale read. The schema and the store's SQL live in
  `controlplane/db` (`queries/` is compiled by sqlc into `store/internal/dbq`, so only `store` can use it), and the
  server never migrates: it refuses to start until `controlplane migrate up` has applied every migration it embeds.
  Identity providers aren't in Postgres, but the account row still serializes writes to them: `Store.WithAccount` runs a
  function under the account's row lock.
- `controlplane/internal/dex` owns accounts' identity providers, which live in Dex as connectors plus one client per
  account. Only it talks to Dex's gRPC API. Dex has no compare-and-swap, so callers hold the account's lock
  (`store.WithAccount`) around every write. ([ADR-0003](docs/adr/0003-dex-is-the-identity-broker.md))
- `controlplane/internal/authhttp` owns the control plane's auth listener handler: the login discovery document and a
  reverse proxy to Dex for only the allowlisted login paths. It makes no trust decisions and talks to nothing but Dex's
  web endpoint (`dex.webUrl`). ([ADR-0013](docs/adr/0013-login-through-the-control-plane.md))
- `internal/temporal` owns the Temporal client configuration (`Config`, the control plane's `temporal:` config key and
  the data plane's `--temporal-*` flags), the lazy `NewClient` every process builds its client with, the task queue
  (`TaskQueue`), and the options every workflow start uses (`StartOptions`). Its `sitewf` package is the contract for
  each site's workflow (`WorkflowID`, the heartbeat update, and `Client`, which wraps the only calls the planes make:
  the data plane's heartbeat and the control plane's `End` when a site is deleted). Its `taskwf` package is the same for
  each task's workflow (`WorkflowID`, `NudgeSignal`, `ReportUpdate`, and `Client`, whose `Start` and `Nudge` the control
  plane calls and whose `Report` the data plane calls). Nothing else builds a Temporal client or a site or task workflow
  ID.
- `controlplane/internal/workflows` holds the workflows and activities the control plane worker runs, one package per
  workflow (`site`, `task`, `sweeper`). Only `controlplane worker` registers them; the servers only start, update,
  signal, and end workflows through `sitewf.Client` and `taskwf.Client`. Activities reach Postgres through `store`, like
  the rest of the control plane. Workflows aren't versioned (no `workflow.GetVersion` shims; there are no users). When a
  change to a workflow's code can't replay old histories, terminate its running workflows on upgrade: site workflows
  restart on the next heartbeat through update-with-start, and task workflows restart from their rows via
  `taskwf.Client.Start`. Terminating task workflows on deploy is safe because the sweeper (`sweeper`, one `task-sweeper`
  workflow per namespace) restarts every unfinished task's workflow, so a task is recovered within about 5 minutes plus
  one sweep's length; it also recovers a task whose start failed in `CreateTask`. Terminating the sweeper itself is safe
  too: every worker starts it at startup and again every 5 minutes (`sweeper.Client.Run`), a no-op while it runs.
  ([ADR-0010](docs/adr/0010-workflows-are-not-versioned.md))
- `controlplane/internal/tasks` owns the task kinds (`Kind`, and the `Registry` of those with an image configured under
  `tasks.images`) and the evaluation rule (`Evaluate`) that decides whether a waiting task is `BLOCKED` or `PENDING`. It
  generates the manifests the operator runs (`Registry.Prepare`) and never talks to Temporal. A kind's Job must pass Pod
  Security `restricted` on its own (non-root, `RuntimeDefault` seccomp, every capability dropped), since sites run tasks
  in a namespace that enforces it.
- `internal/taskresult` owns the result rules (`Normalize`): what a task's result may be and the form it's stored in.
  The operator checks a result with it before reporting it, and the control plane's store checks it again before storing
  it, so the two can't drift apart. Change the rules for a result's shape only there; everything else about a report is
  in `internal/taskstate`.
- `internal/taskstate` owns the task state rules: the states (`State`), their phases (`Phase`: waiting, delivered,
  finished), which states a site may report, the allowed report moves (`Report.Allowed`), and every report rule
  (`Report.Validate`, `MaxReasonChars`, `CapReason`, with the result's shape through `taskresult`). It's pure (no
  Temporal, gRPC, or database imports), and nothing on the report path compares state literals or groups states itself.
  The store applies the rules under the task's row lock and still decides what happens (ownership, which write,
  deadlines). Encodings that can't import it (SQL, the schema, protos, each plane's enum map) are pinned to it by tests.
  ([ADR-0014](docs/adr/0014-task-state-rules-live-in-one-shared-package.md))
- `internal/sitehealth` owns the site health rules: the states (`State`), the overall state (`Overall`, the worst
  evaluated check), every rule a health report must pass (`Validate`), and the reserved `monitor` check. It's pure (no
  Temporal, gRPC, Kubernetes, or database imports), and nothing else derives a site's overall state.
  ([ADR-0015](docs/adr/0015-site-health-rides-the-heartbeat.md))
- `internal/temporalconn` owns connecting to a site's Temporal frontend and Prometheus (TLS, bearer tokens only over
  TLS, no environment proxies, no redirects for the Prometheus token) and the `adminpb` mirror of Temporal's admin API.
  Task binaries and the site health monitor both use it; nothing else builds those connections.
- `internal/taskruntime` owns what a task container gets: the env var names, the credential file keys, the result key,
  and the result Secret's owner (`TaskAPIVersion`, `TaskKind`). The operator writes with it and task binaries read with
  it, so neither can rename its copy alone. The operator's reserved names stay in `operator/internal/tasks`.
- `internal/identity/identitytest` builds throwaway X.509 hierarchies and OIDC issuers for tests. Use it instead of
  hand-rolling certs or tokens.
- `operator/internal/reconciler/<kind>` holds one reconciler package per API kind. Each one's `TestMain` calls
  `reconcilertest.Run` to get envtest and a manager, and registers its reconcilers in the setup callback.
- `operator/internal/tasks` owns the check every task manifest passes before it reaches the API server (`BuildJob`) and
  the names and labels of a task's Job and result Secret. `operator/internal/reconciler/sites` delivers tasks (creates
  `Task`s, sets `spec.cancel`) from heartbeat responses, `operator/internal/reconciler/tasks` runs and reports them, and
  `operator/internal/reconciler/sitecreds` loads a Site's credentials for both.
- `operator/internal/monitor` is the site health monitor (`operator/cmd/monitor`, `/monitor` in the operator image): the
  `site-health` controller, its hysteresis (`Tracker`), and its checks (`checks`, each a pure function of a `Target`
  returning a state and a fixed reason). It's the only writer of `SiteHealth`.
  ([ADR-0015](docs/adr/0015-site-health-rides-the-heartbeat.md))
- `operator/internal/clusters` owns the managed namespace rules: which namespaces managed Temporal clusters may live in
  (`ValidateNamespaces`, checked against the operator's `--managed-namespaces` at startup) and which Site owns each one
  (`Owner`: the oldest Site whose `spec.clusters` lists it, then the lowest name).
  ([ADR-0016](docs/adr/0016-managed-temporal-clusters-are-desired-state.md))
- `operator/internal/clusters/pki` owns a managed cluster's certificates: its CA (`NewCA`, `ParseCA`) and the leaves it
  signs (`CA.Issue`, described by a `Leaf`), and checks one (`CA.Signed`). It's pure (no Kubernetes imports); the
  reconciler stores what it makes. ([ADR-0016](docs/adr/0016-managed-temporal-clusters-are-desired-state.md))
- `operator/internal/clusters/build` owns the typed objects a managed cluster runs as: its ConfigMaps, Services,
  Deployments, and schema Job, with the names and the cluster label (`ClusterLabel`) every one carries. It's pure (no
  client calls), takes the database credentials only as `secretKeyRef`s, and makes only ClusterIP or headless Services.
  ([ADR-0016](docs/adr/0016-managed-temporal-clusters-are-desired-state.md))
- `operator/internal/reconciler/temporalclusters` builds each `TemporalCluster` in a managed namespace: CA, leaf
  Secrets, schema Job, Deployments, Services, and the cluster's conditions. It never creates owner references, never
  deletes anything, and writes only objects that carry its own cluster's label: an object of the same name that has
  another cluster's label, or none, is a `NameConflict` and is left alone. Its Secret reads go through the API reader.
  ([ADR-0016](docs/adr/0016-managed-temporal-clusters-are-desired-state.md))
- `operator/internal/reconciler/monitorcreds` keeps the site health monitor's copy of each opted-in Site's Temporal
  credentials (`SecretName`, `site-<name>-temporal`) in the monitor namespace. It's the only writer of those copies.
  ([ADR-0015](docs/adr/0015-site-health-rides-the-heartbeat.md))

## Security invariants

Both API servers are multi-tenant, so treat these as hard rules. Changing any of them needs an explicit decision from a
maintainer, not a drive-by fix.

- Each plane accepts exactly one principal kind. The control plane serves only users: it authenticates with
  `identity.NewUserAuthenticator` and its TLS config is `tls.NoClientCert` with no trust hooks, so it never requests,
  verifies, or derives identity from a client certificate, and it works behind any L7 proxy. The data plane serves only
  sites: it authenticates with `identity.NewSiteAuthenticator`, never loads a `BrokerVerifier`, and its TLS config is
  `RequireAndVerifyClientCert`, or `VerifyClientCertIfGiven` when `--site-assertion-audience` enables assertions.
  `server.New` rejects any other `ClientAuth` and requires a `TrustStore` exactly when client certificates are verified.
  ([ADR-0002](docs/adr/0002-one-principal-kind-per-plane.md))
- The auth method fixes the principal kind. A site authenticates with its client certificate, either over mTLS or as a
  site assertion: a bearer JWT with `typ` `tmprl-site+jwt`, signed by the leaf's key, carrying `[leaf, issuing CA]` in
  `x5c`. Every other bearer token is a user. Only the `typ` header decides which kind a bearer token is, and the token
  must then pass that kind's verifier in full. On the data plane, a request with a client certificate and any bearer
  token, or with neither, is rejected.
- An assertion's chain gets exactly the checks a TLS client chain gets: verification against the current roots for
  client auth, the chain shape and identity rules below, and the denylist. The signature is checked with the leaf's key
  only after the chain verifies, with `alg` bound to the leaf's key type. Its `aud` must be the server's configured
  audience, it lives at most 5 minutes, and its claims never carry identity.
- A client chain (mTLS or an assertion's `x5c`) must be exactly leaf -> issuing CA -> root. Leaves issued by the root
  are rejected. We hold every CA key. ([ADR-0006](docs/adr/0006-site-identity-lives-in-the-leaf-certificate.md))
- For sites, the identity comes only from the leaf: exactly one `tmprl://accounts/<account-id>` URI SAN and exactly one
  `tmprl://sites/<id>` URI SAN (which must pass `identity.ValidateSiteID`). Any other `tmprl://` URI on a leaf is
  rejected, including the retired `tmprl://service-accounts/<name>`.
  ([ADR-0006](docs/adr/0006-site-identity-lives-in-the-leaf-certificate.md))
- Intermediates carry no identity. One with any `tmprl://` URI SAN is rejected, and certificates never grant roles.
- The denylist revokes by certificate fingerprint (leaf or issuing CA), `account <account-id>`, or
  `site <account-id>/<id>`. Identity entries are what stop a revoked site from renewing. It's checked at every data
  plane TLS handshake, on every RPC authenticated by an assertion, and before either plane signs a certificate. The
  control plane loads it on its own (`identity.Denylist`), with no root bundle.
- Only `sites.v1.SitesService.IssueCertificate` (control plane, account admins, and only for a site that exists in the
  caller's account) and `certificates.v1.CertificatesService.Renew` (data plane, the calling site, keeping its identity)
  mint site certificates. Both go through `server.CertificateSigner` and `identity.CertificateIssuer`, which sets every
  identity field itself (a CSR only contributes its public key). Neither takes an account ID from the request, and both
  refuse identities the denylist blocks. Each plane serves its minting service only when it's given the issuing CA key
  (`issuingCA` on the control plane, `--site-issuing-ca-*` on the data plane).
- Each plane's access rules are its `policy` (an `server.Policy`) in `controlplane/internal/api/server.go` and
  `dataplane/internal/api/server.go`. `Tenant` applies to every tenant-scoped service (`identity.RequireAccount` on the
  control plane, `identity.RequireSite` on the data plane), and `MethodRules` add per-method rules on top. A service
  listed in `MethodRules` denies any method without a rule.
- A service is served by exactly one plane, and its protos live under that plane's directory (`controlplane/`,
  `dataplane/`). Don't serve user-facing APIs on the data plane or site-facing ones on the control plane, and don't
  import the other plane's messages.
- For users, `iss` must be the configured Dex issuer, and the account comes only from the Dex client named by the
  token's single `aud` (`acct-<account-id>`), never from a claim. The token's `federated_claims.connector_id` must be a
  connector that client allows and its account owns (connector IDs are `<account-id>.<suffix>`), and only that
  connector's role claims apply. Dex only sets `federated_claims` when the client requests the `federated:id` scope, so
  clients must ask for `openid federated:id` (plus `groups` or `email` for role claims); a token without it is rejected.
  ([ADR-0003](docs/adr/0003-dex-is-the-identity-broker.md))
- Dex's storage is trust data: it decides which account a token belongs to and which roles it grants. Only the control
  plane writes it, through Dex's gRPC API over mTLS with a client CA dedicated to that API. Dex checks the chain but not
  the name, so any certificate that CA signs can manage every account's identity providers. Limiting the API port to the
  control plane's pods is a NetworkPolicy that belongs to Dex's deployment, not our chart.
- A Dex client never exists with an empty `allowedConnectors`, which Dex reads as "every connector". `dex.Client`
  creates a connector before the client allows it, removes it from the client before deleting it, and deletes the client
  along with the account's last connector. The verifier checks the connector against the client and its account anyway,
  so Dex failing open can't widen access.
- Dex must be v2.46.1 or later (`dex.MinVersion`); earlier versions let token exchange bypass a client's
  `allowedConnectors`. `dex.Dial` refuses older and pre-release versions, so neither the server nor
  `controlplane bootstrap` runs against one.
- None of our connectors live in Dex's config file. Connectors Dex's deployment needs, such as its placeholder `local`,
  go in the control plane's `dex.ignoredConnectors` (`dex.Config.IgnoredConnectors`), which loads skip. There's no
  default, an entry shaped like an account's connector ID is refused, and a client that allows an ignored connector
  fails the load.
- Account admin comes only from the role claims the account's provider names. Global admin comes only from an admin role
  on the platform account's providers (`identity.PlatformAccountID`); no other account's provider or claim can grant it.
  The platform account can't be deleted and its ID is reserved.
  ([ADR-0004](docs/adr/0004-global-admin-only-from-the-platform-account.md))
- Every identity provider write (`dex.Client`'s `CreateConnector`, `PutConnector`, `UpdateConnector`) validates the spec
  before it reaches Dex, and the connector config is built from `dex.ConnectorSpec`, never passed through. Loads
  (`dex.Client.Registrations`, then `BrokerVerifier`'s own checks) are all or nothing, so one client or connector it
  can't load, including anything edited in Dex out of band, stops every account's providers from reloading.
- Role claims grant only `RoleMember` or `RoleAdmin`, one each. Nothing stored can grant `RoleGlobalAdmin`.
- Issuers aren't exclusive to an account. Pointing a connector at another account's identity provider needs that
  provider's client secret, and would only let its users into the connector's own account.
- The platform account's last provider with an admin role claim can't be deleted or lose that claim
  (`errLastPlatformAdmin` in `controlplane/internal/api/identity.go`, checked under the platform account's lock against
  Dex's state), so someone can always become a global admin. The server refuses to start if Dex has no client for the
  platform account.
- The control plane's `identity.NewOIDCHTTPClient` only fetches Dex's discovery document and keys: https only (redirects
  and `jwks_uri` included), always dialed directly (environment proxies such as `HTTPS_PROXY` are ignored, since through
  a proxy the guard would only check the proxy), and never to loopback, private, link-local, or CGNAT addresses unless
  the host is in `oidc.allowedPrivateHosts` or is the keys URL's (`dex.webUrl`'s) host. That host is added only to the
  broker verifier's client (`api.Config.BrokerKeysURL`), for its key fetch, never to `dex.Config.AllowedPrivateHosts`,
  so it doesn't widen which issuers connectors may name. `Authenticator.Authenticate` returns a fixed message per kind
  of failure and only logs the cause, so a token error never echoes the broker's response to the caller.
- Dex fetches the upstream issuers accounts register and has no address guard, so `dex.Client` checks every connector's
  issuer before writing it: an https URL (`identity.ValidateIssuerURL`) whose host resolves only to public addresses,
  unless it's in `oidc.allowedPrivateHosts`. Every identity provider write (create, put, update) also refuses an issuer
  on the broker's own hosts (`dex.Config.Issuer`'s or `dex.Config.WebURL`'s, ignoring case, port, and a trailing dot),
  even one in `oidc.allowedPrivateHosts`, so a write never federates Dex to itself; `dex.Dial` requires both. Loads
  don't re-check it: they're all or nothing, so refusing there would stop every account's providers from reloading. A
  refused issuer gets a fixed message and the cause is only logged, so internal DNS results never reach the caller. The
  check can't stop DNS rebinding, so Dex's deployment must also block its egress to those ranges with a NetworkPolicy.
- The chart owns the bootstrap connector: every `helm install` and `helm upgrade` runs `controlplane bootstrap`, which
  replaces the platform account's `platform.bootstrap` connector in Dex with its flags, role claims and
  `requireRoleClaim` included. Manage any other platform provider through the API.
- Roles live in `Tenant.Roles` and are checked with `Tenant.Is`. Global admin is its own role (`RoleGlobalAdmin`), set
  only by `BrokerVerifier.Verify` for `RoleAdmin` on the platform account, and never inferred from `RoleAdmin` alone, so
  an account admin is never mistaken for a global admin. A tenant with an empty account fails closed.
- Every account ID, whether from a certificate, a Dex client or connector, or a request, must pass
  `identity.ValidateAccountID`. Account ID fields in protos must use the `(accounts.v1.account_id)` rule, which is kept
  in sync with it, and `(buf.validate.field).required = true`, without which an unset account ID skips the rule.
- Every verified chain must agree on the account.
- A reload failure keeps the last good roots, denylist, or broker registrations. Never fall back to "trust nothing" or
  "deny nothing". ([ADR-0005](docs/adr/0005-trust-data-polls-and-keeps-last-good.md))
- The health port (`server.Server.HealthHandler`; `health.addr` in the control plane's config file,
  `--health-bind-address` on the data plane) is unauthenticated plain HTTP for load balancers and kubelet probes. It
  only reports liveness and readiness; never add routes that reveal tenant, trust, or request data, and never serve it
  on the gRPC port.
- The auth port (`authhttp`, `auth.addr`) is unauthenticated HTTPS. It serves only the discovery document and the
  allowlisted Dex login paths, never Dex's API, the gRPC API, or routes revealing tenant, trust, or request data.
- Handlers get the caller's account from `identity.TenantFromContext`. Don't derive it from request fields, except in
  the global-admin-only services below, whose RPCs act on the account named in the request.
- Tenant-scoped RPCs require an account (the `policy.Tenant` rule), so a tenant with an empty account ID never reaches a
  handler. A global admin's account is the platform account, so it can use tenant-scoped services, but only scoped to
  the platform account. Services are tenant-scoped unless listed otherwise in their plane's `policy`; `server.Policy`
  documents how it's applied.
- `caller.v1.CallerService` is tenant-scoped and open to any signed-in user (it has no `MethodRules` entry). It returns
  only the caller's own tenant: account, roles, subject, and email. Its `Role` enum is separate from `identity.v1.Role`,
  which must never include global admin.
- `tasks.v1.TasksService` is tenant-scoped and open to any user of the account (it has no `MethodRules` entry). It
  returns only the caller's account's tasks: its RPCs take the account from `identity.TenantFromContext`, so another
  account's task is `NotFound`.
- The exceptions are `accounts.v1.AccountsService`, `identityadmin.v1.IdentityAdminService`,
  `siteadmin.v1.SiteAdminService`, and `taskadmin.v1.TaskAdminService`: their RPCs act on the account ID in the request,
  so the control plane requires a global admin for every RPC on them (`policy.GlobalAdminOnly`). Global-admin-only
  services exist only on the control plane.
- `siteadmin.v1.SiteAdminService.ListSiteHealth` is the one RPC that reads across accounts with no account field
  (`store.ListSiteHealth` is the one store read that does). It returns only sites with monitoring on in active accounts,
  and its state filter is the read-time state the API serves (a site not heard from in over three minutes is `UNKNOWN`),
  taken at the same instant as the health it returns.
- Every site workflow ID (`sitewf.WorkflowID`, `site/<account-id>/<site-id>`) comes from the caller's tenant: on the
  data plane, `status.v1.StatusService.Heartbeat` takes the account and site from the verified site identity (mTLS or an
  assertion), never from the request; on the control plane, `DeleteSite` takes the account from
  `identity.TenantFromContext`. The site workflow takes its account and site only from its own ID, never from its input
  or an update's arguments, so a caller can only reach its own site's workflow.
- A site's health (the `sites` health columns and `site_health_events`) is written only by its site workflow, through
  `store.RecordSiteStatus`, which re-checks it with `sitehealth.Validate` (health is site-authored) and, under the
  site's row lock, adds an event only when a check's state or the overall state changes (`sitehealth.SameStates`, shared
  with the workflow) or monitoring turns off. The workflow records the reserved `monitor` check, UNKNOWN "no contact",
  for a site that reports health and sends nothing for three minutes, and the API serves that for any site last heard
  from over three minutes ago. `SitesService.ListSiteHealthEvents` takes the account from `identity.TenantFromContext`
  and requires an account admin, like the rest of `SitesService`; another account's site is `NotFound`.
- A heartbeat's response (the site's `PENDING` tasks and the delivered ones it should cancel) comes only from Postgres:
  the site workflow's `Deliveries` activity reads the calling site's tasks from the store. The heartbeat's own status
  (its tasks flag and allowlist) only narrows that read (no tasks without the flag, none whose images the allowlist
  lacks; cancellations always), and never changes what anything writes.
  ([ADR-0007](docs/adr/0007-unary-heartbeats-carry-task-delivery.md))
- The data plane serves `taskreports.v1.TaskReportsService`, tenant-scoped to the calling site (`identity.RequireSite`,
  no `MethodRules` entry). `Report` takes the account and the reporting site from the verified site identity, never the
  request, and sends the report to `taskwf.WorkflowID` built from the tenant's account and the requested task. A task
  that's unknown or belongs to another site is `NotFound`, so a site learns nothing about tasks that aren't its own.
  `FailedPrecondition` on a report is terminal for the operator: the control plane already finished the task, so
  retrying the report can't succeed.
- A task's workflow (`taskwf.WorkflowID`, `task/<account-id>/<task-id>`) has no input and takes its account and task
  only from its own ID, so a workflow started for an ID with no row has nothing to act on. Its activities take only
  those IDs, read their authority (the task and its site's last reported status) from Postgres, and change a task's
  state only through the store's guarded transitions (`SetTaskWaitState`, `ExpireTask`, ...), which lock the row and
  refuse any move its current state doesn't allow, since anything holding the namespace's credentials can schedule them.
  Signals carry no data: `taskwf.NudgeSignal` only tells the workflow to re-read its task.
  ([ADR-0009](docs/adr/0009-postgres-is-every-activitys-authority.md))
- A site's report (`taskwf.ReportUpdate`) is the one exception: its authority is the reporting site, so `RecordReport`
  also takes the report (site, state, reason, result). `store.ReportTask` still decides: a task another site owns is
  `ErrNotFound`, and a move other than `BLOCKED`/`PENDING` to `ACCEPTED`, `ACCEPTED` to `RUNNING`, `SUCCEEDED`, or
  `FAILED`, `RUNNING` to `SUCCEEDED` or `FAILED`, or `ACCEPTED`/`RUNNING` to `CANCELLED` once a cancellation was
  requested is `ErrInvalidTransition`. A state a site can never report (`BLOCKED`, `PENDING`, `EXPIRED`) is
  `ErrInvalidReport`, refused before the task is read. Repeating the current state changes nothing but the task's
  `last_reported_at`. A result is allowed only with `SUCCEEDED` or `FAILED` (rejected with any other state), and must be
  a JSON object whose numbers fit a float64 (none past its range, none that underflow to zero unless written as zero,
  none with a scale past 16383 digits or an exponent past 1073741823, which Postgres rejects) and that nests at most 64
  levels (objects and arrays both count). The result crosses Temporal as `[]byte` (`taskwf.Report.Result`), never
  `json.RawMessage`, which Temporal's JSON converter re-encodes with HTML escaping, so a result the operator accepted
  could arrive too big. An `ACCEPTED` or `RUNNING` task whose site sends no report on it for `store.TaskReportTimeout`
  fails.
- Task results never carry secrets. A result is reported to the control plane, stored in Postgres, and returned to every
  user of the account, so a kind whose output is secret (a private key, say) keeps it in the site's cluster and returns
  only what's safe to share.
- Only `controlplane worker` executes workflows and activities. The servers and the data plane are only Temporal
  clients. The worker's config file (`config.Worker`) holds only `databaseUrl`, `health`, and `temporal`, and refuses
  any other key, and the chart's worker Deployment mounts only its config and the Temporal Secrets, so the worker is
  never given the issuing CA, Dex's API client certificate, or serving TLS material.
  ([ADR-0008](docs/adr/0008-data-plane-reaches-control-plane-through-temporal.md))
- A heartbeat's `health` (`status.v1.SiteHealth`) comes only from the operator, and only from a `SiteHealth` its Site
  controls (which limits it to what the monitor and cluster admins wrote: a controller reference proves who can create
  `SiteHealth`s, not who did; only the monitor's ClusterRole grants that): results over a minute old go as the reserved
  `monitor` check, UNKNOWN "monitor stale", and a missing, foreign, empty, or invalid one as "monitor not reporting", so
  a bad `SiteHealth` never fails the heartbeat. Health carries checks with fixed reasons and an age measured on the
  site, never an overall state (the control plane derives it). The data plane refuses a heartbeat whose health
  `sitehealth.Validate` refuses (`InvalidArgument`), and passes the rest to the site workflow as
  `sitewf.Heartbeat.Health`; the wire states are pinned to `sitehealth.States()` on both sides. Since a refused
  heartbeat also loses its task delivery, health's rules and states only ever loosen or grow on the data plane before
  operators send anything new: add an enum value, or relax a rule, on the data plane first; never tighten a rule
  operators may already break without a release in between that stops them breaking it.
- The site health monitor reads Secrets only in its own namespace, and only the operator's credentials copies there (its
  cache selects them by label, its Role grants nothing more); it never reads the operator's namespace and never talks to
  the data plane. Its cluster-wide access is read on `sites` and write on `sitehealths`. Each `SiteHealth` is named for
  its Site and controlled by it, and holds only fixed reasons (never addresses, hostnames, or raw errors). It checks
  `HostPort` and runs `temporalconn.Config.Validate` before dialing.
- The site health monitor's namespace (`--monitor-namespace`, the chart's `monitor.namespace`) is never the operator's
  own namespace, where the site credentials live, or the task namespace: the operator refuses to start and the chart
  fails to render when they're equal. The operator's Secret access there is a Role the chart creates, never a
  kubebuilder marker. For each Site with `spec.monitoring.enabled` and a `spec.temporal.credentialsSecretName`,
  `monitorcreds` copies only the recognized keys (`taskruntime.CredentialFiles()`), never from a site's identity Secret
  (`sitecreds.IsIdentity`), into a Secret the Site controls, keeps it in sync with its source (unlike a task's copy, the
  monitor is long-lived), and deletes it as soon as it isn't wanted (monitoring off, no credentials Secret, a missing or
  empty source, or the Site deleted). A Secret there that the Site doesn't control is never changed or deleted, even
  with the copy's name. ([ADR-0015](docs/adr/0015-site-health-rides-the-heartbeat.md))
- Managed Temporal clusters live only in the managed namespaces (`--managed-namespaces`, the chart's
  `temporal.managedNamespaces`), which are never the operator's own, the task, or the monitor namespace, never a system
  namespace (`default`, `kube-*`), and never repeat: the operator refuses to start and the chart fails to render
  otherwise. The chart creates them with `helm.sh/resource-policy: keep`, so `helm uninstall` never deletes a customer's
  Temporal. The operator's access there is Roles the chart creates, never a ClusterRole or kubebuilder marker. A Site
  uses one only when its `spec.clusters` lists it and no older Site does (`clusters.Owner`).
  ([ADR-0016](docs/adr/0016-managed-temporal-clusters-are-desired-state.md))
- Everything a managed cluster is built from lives in the managed namespaces, where the operator's access is a Role per
  namespace the chart creates, never a ClusterRole or kubebuilder marker (so `temporalclusters` carries no RBAC marker).
  The Role has no `delete` and no `list` or `watch` on Secrets. Secrets there are never cached: the reconciler reads
  them through the API reader (never add the managed namespaces to the Secret cache or watch Secrets) and creates or
  updates them through the client. Its other kinds (`TemporalCluster`, Deployments, Services, ConfigMaps, Jobs) are
  cached there with no label selector, so it sees objects it didn't create.
  ([ADR-0016](docs/adr/0016-managed-temporal-clusters-are-desired-state.md))
- A cluster's CA Secret (`<cluster>-ca`) is created once and never overwritten or deleted by the operator: one that
  can't be parsed stops the reconcile and says so, since replacing the CA would invalidate every leaf. Leaves are
  renewed 30 days before they expire (replaced once `CA.Signed` fails 30 days ahead, and always when the CA didn't sign
  them), and a renewed leaf rolls the pods that mount it: a hash of the leaf's certificate (never its key) rides on the
  Pod template. A Ready cluster is requeued every 12 hours so renewal doesn't wait on the manager's resync.
- Nothing the reconciler creates has an owner reference, and it never deletes: a cluster that loses its authority, or
  whose `TemporalCluster` is deleted, keeps running. It never takes over an object that another cluster, or anyone else,
  owns: every object it writes carries `build.ClusterLabel` with its own cluster's name, and one that exists without it
  is a `NameConflict` (the cluster reports it and stops) rather than being updated.
- The operator never reads a cluster's database password. The pods reach it through `secretKeyRef`s to the customer's
  database Secret; the operator reads that Secret (uncached) only to check it holds every required non-empty key, and
  its values never reach a log line, status, condition, or event.
- The operator runs tasks only in its task namespace (`--task-namespace`, the chart's `tasks.namespace`), which is never
  its own namespace, where the site credentials live: the operator refuses to start and the chart fails to render when
  they're equal. Jobs, result Secrets, Temporal access copies, and `Task`s exist only there, and the operator's access
  to them is a Role the chart creates there, never a ClusterRole. Its only cluster-wide permission for tasks is `create`
  on `subjectaccessreviews`, so no kubebuilder RBAC marker may grant `jobs`, `secrets`, `pods`, or `tasks`. It never
  `update`s a result Secret: the task writes it as the task ServiceAccount.
  ([ADR-0011](docs/adr/0011-tasks-are-operator-gated-jobs.md))
- A task manifest comes from the control plane, which a site's cluster doesn't fully trust. The operator runs it only
  through `tasks.BuildJob`, which refuses any image outside the Site's `spec.tasks.allowedImages`, host namespaces and
  ports, node-level and credential-bearing volumes (`hostPath`, Secret, ConfigMap, ...), privileged containers,
  privilege escalation, added capabilities, and unconfined seccomp, AppArmor, or SELinux. It overrides the Job's
  namespace, name, labels, owner, and ServiceAccount (the Site's `spec.tasks.serviceAccountName`) whatever the manifest
  says, and turns privilege escalation off. A task's permissions are checked against that ServiceAccount with a
  `SubjectAccessReview` before its Job is created, and the operator never grants them itself. Pod Security `restricted`
  on the task namespace is a second layer, not a substitute.
  ([ADR-0011](docs/adr/0011-tasks-are-operator-gated-jobs.md))
- Deliveries are at least once, so a delivered task whose `Task` already exists is left alone. The operator reports a
  task only with its own Site's credentials, and a `FailedPrecondition` or `NotFound` answer to a report is terminal: it
  deletes the Job, stops reporting, and marks the `Task` `Ended`.
- A task gets Temporal access only when both sides agree, so the control plane alone can't grant it. The kind asks
  (`TemporalAccess()`, delivered as `Task` `spec.temporalAccess`), and the Site shares it (`spec.temporal`, with
  `allowedImages` within `spec.tasks.allowedImages`). Only a gated container (a container or init container whose image
  is exactly in `spec.temporal.allowedImages`) gets the `TMPRL_TEMPORAL_*` and `TMPRL_PROMETHEUS_*` env and the
  credentials mount. A task with `temporalAccess` is refused before anything is created when the Site has no
  `spec.temporal`, no container is gated, or the credentials Secret is missing or empty.
  ([ADR-0012](docs/adr/0012-task-temporal-access-needs-both-sides.md))
- A gated container's environment, files, and name resolution are the operator's alone, so the manifest can't redirect
  or intercept where the credentials go (`SSL_CERT_FILE`, proxies, a `TMPRL_` setting the Site left unset).
  `tasks.BuildJob` refuses, in every container, any env var starting with `TMPRL_` (the operator owns the prefix); in a
  gated container, any `env`, `envFrom`, `command`, `volumeMounts`, or `volumeDevices` (`args` and `workingDir` stay
  allowed: kinds pass their parameters as args) and any exec probe or lifecycle hook (which would run any binary in the
  image with that env and mount); and, when the task has Temporal access, pod `hostAliases`, `dnsConfig`, any
  `dnsPolicy` but `ClusterFirst` or `Default`, `hostname`, `subdomain` (the kubelet writes both into `/etc/hosts`), and
  `shareProcessNamespace: true` (another container could read a gated process's `/proc`), and a Job `parallelism` or
  `completions` above 1 (the credentials go to one pod at a time, which writes the one result). A task binary that uses
  Temporal access must ignore proxy env (gRPC `WithNoProxy`, an HTTP `Transport` with `Proxy` nil) and take its
  connection targets only from the operator's env, never from args.
- Neither Temporal credentials copy (a task's or the monitor's) is ever made from a site's identity Secret: one of type
  `kubernetes.io/tls`, or one any Site names as its `spec.credentialsSecretName` (`sitecreds.IsIdentity`). Its `tls.crt`
  and `tls.key` are among the recognized keys, so pointing `spec.temporal.credentialsSecretName` at another Site's
  identity would otherwise copy that site's key out of the operator's namespace. A task is refused, and the monitor gets
  no copy.
- The Temporal credentials copy (`task-<id>-temporal`, Opaque, in the task namespace) holds only the recognized keys
  (`tls.crt`, `tls.key`, `ca.crt`, `token`, `prometheus-token`, `prometheus-ca.crt`) and is owned by the `Task`. The
  operator deletes it as soon as the Job is deleted, found missing, or finished, before any report, so a failed report
  can't leave it behind; the owner reference is only the fallback. It's never re-copied, so a running task keeps the
  credentials it started with. Credentials never appear in a result, log line, Job or Pod spec, condition, event, or
  refusal reason.
- The volume name `tmprl-temporal`, every path under `/var/run/tmprl`, and every env var starting with `TMPRL_` are
  reserved: `tasks.BuildJob` refuses a manifest that uses them (as a volume, `volumeMount`, `volumeDevice`, or env var),
  whether or not the task has Temporal access.
- The operator's task-namespace Role has `delete` on Secrets for the Temporal copy only. Tasks write results with
  `update` only, through `tasks/internal/result.Write`, which keeps the `Task` as the Secret's controller (every task
  container gets `TMPRL_TASK_UID` for it). Never grant a task ServiceAccount `get` or `list` on Secrets: it would read
  the Temporal credentials.

## Code conventions

- Go 1.27. Prefer modern stdlib idioms (`t.Context()`, `slices`, `maps`, range-over-int, etc.).
- Wrap comments at 80 columns. Doc comments explain why and what callers can rely on, not a line-by-line restatement.
- Errors: wrap with `%w` and say what was being done (`"loading client trust configuration: %w"`). Return errors rather
  than logging and continuing, except in background loops like `TrustStore.Run`.
- Keep things unexported unless they need to be exported.
- Exported vars, consts, funcs, etc. should have meaningful godoc comments
- Packages, when more than one file exists, should have a doc.go file with package-level godoc comments.
- In general types in a file should be in a single `type ()` block, similar for constants (unless iota is an issue), and
  vars. The exception is when there is only one.
- All files should have the following order: package, const, vars, types, exported pure functions, methods (grouped by
  type, exported, then unexported per group), then pure unexported functions.

## Proto conventions

- Every file uses `edition = "2024"` and keeps its default explicit field presence; don't override
  `features.field_presence`. protovalidate skips every rule on an unset field unless it's `required`, so a field whose
  rules must reject a missing value also needs `(buf.validate.field).required = true`. Test both the unset and the
  explicitly empty case.
- Go code uses the opaque API, edition 2024's default: build messages with `T_builder{...}.Build()`, read them with
  getters, and change them with setters. Generated structs have no exported fields.
- Every file sets `features.default_symbol_visibility = STRICT`: messages and enums are local to their file unless
  declared `export`, and nested types can't be exported. Mark a top-level type `export` when another file uses it.
- buf can't set feature defaults for a whole module, so `features_test.go` in each plane's `api/` and in the `adminpb`
  mirror (`internal/temporalconn/adminpb`) checks that every `.proto` declares `STRICT` and that no field has implicit
  presence. A new proto package needs a blank import there.
- Follow [1-1-1](https://protobuf.dev/best-practices/1-1-1/) where it makes sense: one top-level message, enum, service,
  or extension per file, named for it in snake_case (`provider.proto` holds `Provider`).
- An RPC's request and response share one file named for the RPC (`create_provider.proto` holds `CreateProviderRequest`
  and `CreateProviderResponse`). A message used by more than one RPC gets its own file.
- Each package's service lives in `service.proto`, and its predefined validation rules (extensions) in `validate.proto`.
- Nest a message inside the one message that uses it rather than giving it a file, as long as no other file needs it. A
  type other files use must be top-level (`ProviderSpec`, which the create and update requests share).
- It's a guideline: when types are tightly coupled enough to read better together, or splitting would create an import
  cycle, keep them in one file and say why in a comment.

## Testing conventions

- Use `testify/require` only. No `assert`, no bare `t.Fatal`/`t.Errorf`.
- Table-driven tests with `t.Run` for input variations. Name subtests as behavior ("a corrupt denylist keeps the
  previous denylist").
- Test behavior where it lives: unit test a package directly, and keep cross-package tests to checking the wiring (for
  example, `dataplane` tests prove the trust hooks are installed, `server` tests cover the shared plumbing, and
  `identity` tests cover the trust rules).
- Proto validation rules are tested next to the proto (e.g. `dataplane/api/status/v1/heartbeat_test.go`).
- Prefer `require.Eventually`/`require.Never` with short intervals over sleeps for anything asynchronous, and run
  concurrency-sensitive tests with `-race` (`dev test` does).
- Tests should test the public API and be in their own `_test` package.
- Tests should use t.Parallel() unless that would cause an issue
- Consider testing/synctest when testing concurrency

## Commits

- Conventional Commits: `type(scope): subject`, scope is usually the package (`controlplane`, `dataplane`, `server`,
  `api`, `identity`). Leave out the scope when a change spans several areas.
- Subject at most 72 characters, imperative mood. Body wrapped at 72 that explains the problem and why this fix, for a
  reader who knows the codebase but not the context.
- Stage files explicitly; never `git add .` or `git add -A`.
