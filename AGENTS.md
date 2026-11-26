# Agent guide

Guidance for coding agents working in this repo. Read `.github/CONTRIBUTING.md` first: it covers setup, every `dev`
command, the project layout, and which files are generated. This file only adds what an agent needs on top of that.

## What this is

A Kubernetes operator (`operator/`) plus two multi-tenant gRPC API servers built on `internal/server`:

- the control plane (`controlplane/`), which users call with OIDC bearer tokens to manage accounts and issue service
  accounts' first certificates;
- the data plane (`dataplane/`), which service accounts such as the operator call with their client certificates (over
  mTLS or as signed assertions) to register sites and renew their certificates.

Identity and trust live in `internal/identity`.

## Verifying a change

Use the `dev` tasks, not ad hoc commands, so you match CI:

| Step           | Command                                       | Notes                                                                 |
| -------------- | --------------------------------------------- | --------------------------------------------------------------------- |
| Format         | `dev fmt`                                     | runs `go fix` and `golangci-lint fmt`                                 |
| Lint           | `dev lint`                                    |                                                                       |
| Test           | `dev test` or `dev test ./internal/identity/` | runs with `-race`; sets up envtest                                    |
| Generated code | `dev generate`                                | needed after changing protos, `api/` types, or `+kubebuilder` markers |
| Migrations     | `dev migrate:diff`, `dev migrate:check`       | needed after changing `controlplane/db/schema.sql`                    |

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
  composes), the OIDC issuer registrations (which an `IssuerStore` loads from an `IssuerSource`, the control plane's
  database), reloading all three, and deriving the `Tenant` from a verified chain or bearer token. Its `doc.go`
  describes the model and how each plane wires it up.
- `internal/server` owns the gRPC server plumbing every API server shares: TLS, connection limits, the interceptor
  chain, `Policy` authorization, health and reflection, and the service account `CertificateSigner`. It hosts no
  services and makes no trust decisions; a `Plane` supplies those. `servertest` has its test helpers.
- Each plane's directory is self-contained: `api/` holds its protos and generated code, `cmd/server` its binary, and
  `internal/api` its server. `controlplane/internal/api` and `dataplane/internal/api` each own their server's `Config`,
  `NewServer` (which builds its `server.Plane`), `policy`, and service implementations. They consume `identity` and
  `server` through their exported APIs and shouldn't reimplement any trust logic.
- `controlplane/internal/store` owns the control plane's records in Postgres. Only the control plane talks to the
  database; the data plane gets control plane data through an API, never a connection. Store methods return sentinel
  errors (`store.ErrNotFound`, ...) that handlers map to status codes; any other error is logged and returned as
  `Internal`, so database errors never reach callers. A single-statement change needs no transaction. A change that
  reads before it writes, or touches more than one row or table, runs in `Store.inTx`, and one that depends on a row's
  current state locks it first (`GetAccountForUpdate`, i.e. `SELECT ... FOR UPDATE`): under Postgres's default READ
  COMMITTED, anything else can act on a stale read. The schema and the store's SQL live in `controlplane/db` (`queries/`
  is compiled by sqlc into `store/internal/dbq`, so only `store` can use it), and the server never migrates: it refuses
  to start until `controlplane migrate up` has applied every migration it embeds.
- `internal/identity/identitytest` builds throwaway X.509 hierarchies and OIDC issuers for tests. Use it instead of
  hand-rolling certs or tokens.
- `operator/internal/reconciler/<kind>` holds one reconciler package per API kind. Each one's `TestMain` calls
  `reconcilertest.Run` to get envtest and a manager, and registers its reconcilers in the setup callback.

## Security invariants

Both API servers are multi-tenant, so treat these as hard rules. Changing any of them needs an explicit decision from a
maintainer, not a drive-by fix.

- Each plane accepts exactly one principal kind. The control plane serves only users: it authenticates with
  `identity.NewUserAuthenticator` and its TLS config is `tls.NoClientCert` with no trust hooks, so it never requests,
  verifies, or derives identity from a client certificate, and it works behind any L7 proxy. The data plane serves only
  service accounts: it authenticates with `identity.NewServiceAccountAuthenticator`, never loads an `IssuerStore`, and
  its TLS config is `RequireAndVerifyClientCert`, or `VerifyClientCertIfGiven` when `--sa-assertion-audience` enables
  assertions. `server.New` rejects any other `ClientAuth` and requires a `TrustStore` exactly when client certificates
  are verified.
- The auth method fixes the principal kind. A service account authenticates with its client certificate, either over
  mTLS or as a service account assertion: a bearer JWT with `typ` `tmprl-sa+jwt`, signed by the leaf's key, carrying
  `[leaf, issuing CA]` in `x5c`. Every other bearer token is a user. Only the `typ` header decides which kind a bearer
  token is, and the token must then pass that kind's verifier in full. On the data plane, a request with a client
  certificate and any bearer token, or with neither, is rejected.
- An assertion's chain gets exactly the checks a TLS client chain gets: verification against the current roots for
  client auth, the chain shape and identity rules below, and the denylist. The signature is checked with the leaf's key
  only after the chain verifies, with `alg` bound to the leaf's key type. Its `aud` must be the server's configured
  audience, it lives at most 5 minutes, and its claims never carry identity.
- A client chain (mTLS or an assertion's `x5c`) must be exactly leaf -> issuing CA -> root. Leaves issued by the root
  are rejected. We hold every CA key.
- For service accounts, the identity comes only from the leaf: exactly one `tmprl://accounts/<account-id>` URI SAN and
  exactly one `tmprl://service-accounts/<name>` URI SAN (which must pass `identity.ValidateServiceAccountName`). Any
  other `tmprl://` URI on a leaf is rejected.
- Intermediates carry no identity. One with any `tmprl://` URI SAN is rejected, and certificates never grant roles.
- The denylist revokes by certificate fingerprint (leaf or issuing CA), `account <account-id>`, or
  `service-account <account-id>/<name>`. Identity entries are what stop a revoked service account from renewing. It's
  checked at every data plane TLS handshake, on every RPC authenticated by an assertion, and before either plane signs a
  certificate. The control plane loads it on its own (`identity.Denylist`), with no root bundle.
- Only `serviceaccounts.v1.ServiceAccountsService.IssueCertificate` (control plane, account admins) and
  `certificates.v1.CertificatesService.Renew` (data plane, the calling service account, keeping its identity) mint
  service account certificates. Both go through `server.CertificateSigner` and `identity.CertificateIssuer`, which sets
  every identity field itself (a CSR only contributes its public key). Neither takes an account ID from the request, and
  both refuse identities the denylist blocks. Both planes hold the issuing CA key.
- Each plane's access rules are its `policy` (an `server.Policy`) in `controlplane/internal/api/server.go` and
  `dataplane/internal/api/server.go`. `Tenant` applies to every tenant-scoped service (`identity.RequireAccount` on the
  control plane, `identity.RequireServiceAccount` on the data plane), and `MethodRules` add per-method rules on top. A
  service listed in `MethodRules` denies any method without a rule.
- A service is served by exactly one plane, and its protos live under that plane's directory (`controlplane/`,
  `dataplane/`). Don't serve user-facing APIs on the data plane or service-account-facing ones on the control plane, and
  don't import the other plane's messages.
- For users, the account comes only from the one identity provider registration that matches the token's `iss` and
  `aud`, never from a claim. `(issuer, audience)` pairs are unique across all registrations, and a token whose `iss` and
  `aud` match zero or several registrations is rejected.
- Account admin comes only from the role claims the account's provider names. Global admin comes only from an admin role
  on the platform account's providers (`identity.PlatformAccountID`); no other account's provider or claim can grant it.
  The platform account can't be deleted and its ID is reserved.
- Every identity provider write (`store.CreateIdentityProvider`, `UpdateIdentityProvider`, `Bootstrap`) checks the
  provider with `identity.ValidateIssuerRegistration` before it's persisted. `IssuerStore` loads are all or nothing, so
  one row it can't load would stop every account's providers from reloading.
- Role claims grant only `RoleMember` or `RoleAdmin`, one each. Nothing stored can grant `RoleGlobalAdmin`.
- Account admins (`identity.v1.IdentityService`) can't register, or change a provider's issuer to, an issuer that any
  other account registers, deleted accounts included (`store.ExclusiveIssuer`, checked under the issuer's advisory
  lock). Edits that keep a provider's issuer are allowed even after a global admin shares that issuer. The one exception
  is an issuer listed exactly in the control plane's `oidc.sharedIssuers` (`api.Config.SharedIssuers`), such as Google,
  whose tokens carry a single audience per client: account admins may register it with their own audience. Only
  operators add to that list. Any other issuer is shared across accounts only by global admins, through
  `identityadmin.v1.IdentityAdminService`.
- The platform account's last provider with an admin role claim can't be deleted or lose that claim
  (`store.ErrLastPlatformAdmin`), so someone can always become a global admin.
- OIDC discovery and key fetches go through `identity.NewOIDCHTTPClient`: https only (redirects and `jwks_uri`
  included), always dialed directly (environment proxies such as `HTTPS_PROXY` are ignored, since through a proxy the
  guard would only check the proxy), and never to loopback, private, link-local, or CGNAT addresses unless the host is
  in `oidc.allowedPrivateHosts`. Whoever registers an issuer chooses those URLs. `Authenticator.Authenticate` returns a
  fixed message per kind of failure and only logs the cause, so a token error never echoes an identity provider's
  response to the caller.
- The chart owns the bootstrap provider: every `helm install` and `helm upgrade` runs `controlplane bootstrap`, which
  resets the role claims and `require_role_claim` of the `controlplane.bootstrap.platform` (issuer, audience) provider.
  Manage any other platform provider through the API.
- Roles live in `Tenant.Roles` and are checked with `Tenant.Is`. Global admin is its own role (`RoleGlobalAdmin`), set
  only by `IssuerStore.Verify` for `RoleAdmin` on the platform account, and never inferred from `RoleAdmin` alone, so an
  account admin is never mistaken for a global admin. A tenant with an empty account fails closed.
- Every account ID, whether from a certificate, an issuer registration, or a request, must pass
  `identity.ValidateAccountID`. Account ID fields in protos must use the `(accounts.v1.account_id)` rule, which is kept
  in sync with it, and `(buf.validate.field).required = true`, without which an unset account ID skips the rule.
- Every verified chain must agree on the account.
- A reload failure keeps the last good roots, denylist, or issuers. Never fall back to "trust nothing" or "deny
  nothing".
- The health port (`server.Server.HealthHandler`; `health.addr` in the control plane's config file,
  `--health-bind-address` on the data plane) is unauthenticated plain HTTP for load balancers and kubelet probes. It
  only reports liveness and readiness; never add routes that reveal tenant, trust, or request data, and never serve it
  on the gRPC port.
- Handlers get the caller's account from `identity.TenantFromContext`. Don't derive it from request fields, except in
  the global-admin-only services below, whose RPCs act on the account named in the request.
- Tenant-scoped RPCs require an account (the `policy.Tenant` rule), so a tenant with an empty account ID never reaches a
  handler. A global admin's account is the platform account, so it can use tenant-scoped services, but only scoped to
  the platform account. Services are tenant-scoped unless listed otherwise in their plane's `policy`; `server.Policy`
  documents how it's applied.
- The exceptions are `accounts.v1.AccountsService` and `identityadmin.v1.IdentityAdminService`: their RPCs act on the
  account ID in the request, so the control plane requires a global admin for every RPC on them
  (`policy.GlobalAdminOnly`). Global-admin-only services exist only on the control plane.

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
- buf can't set feature defaults for a whole module, so `features_test.go` in each plane's `api/` checks that every
  `.proto` declares `STRICT` and that no field has implicit presence. A new proto package needs a blank import there.
- Follow [1-1-1](https://protobuf.dev/best-practices/1-1-1/) where it makes sense: one top-level message, enum, service,
  or extension per file, named for it in snake_case (`provider.proto` holds `Provider`).
- An RPC's request and response share one file named for the RPC (`create_provider.proto` holds `CreateProviderRequest`
  and `CreateProviderResponse`). A message used by more than one RPC gets its own file.
- Each package's service lives in `service.proto`, and its predefined validation rules (extensions) in `validate.proto`.
- Nest a message inside the one message that uses it rather than giving it a file, as long as no other file needs it.
  A type other files use must be top-level (`ProviderSpec`, which the create and update requests share).
- It's a guideline: when types are tightly coupled enough to read better together, or splitting would create an import
  cycle, keep them in one file and say why in a comment.

## Testing conventions

- Use `testify/require` only. No `assert`, no bare `t.Fatal`/`t.Errorf`.
- Table-driven tests with `t.Run` for input variations. Name subtests as behavior ("a corrupt denylist keeps the
  previous denylist").
- Test behavior where it lives: unit test a package directly, and keep cross-package tests to checking the wiring (for
  example, `dataplane` tests prove the trust hooks are installed, `server` tests cover the shared plumbing, and
  `identity` tests cover the trust rules).
- Proto validation rules are tested next to the proto (e.g. `dataplane/api/sites/v1/register_test.go`).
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
