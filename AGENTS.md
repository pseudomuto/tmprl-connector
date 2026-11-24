# Agent guide

Guidance for coding agents working in this repo. Read `.github/CONTRIBUTING.md` first: it covers setup, every `dev`
command, the project layout, and which files are generated. This file only adds what an agent needs on top of that.

## What this is

A Kubernetes operator (`cmd/operator`, `internal/reconciler`, `api/v1alpha1`) plus a multi-tenant gRPC control plane
(`cmd/server`, `internal/controlplane`) that sites register with. Clients are identified by client certificates (service
accounts, over mTLS or as signed assertions) or OIDC bearer tokens (users) (`internal/identity`).

## Verifying a change

Use the `dev` tasks, not ad hoc commands, so you match CI:

| Step           | Command                                       | Notes                                                                 |
| -------------- | --------------------------------------------- | --------------------------------------------------------------------- |
| Format         | `dev fmt`                                     | runs `go fix` and `golangci-lint fmt`                                 |
| Lint           | `dev lint`                                    |                                                                       |
| Test           | `dev test` or `dev test ./internal/identity/` | runs with `-race`; sets up envtest                                    |
| Generated code | `dev generate`                                | needed after changing protos, `api/` types, or `+kubebuilder` markers |

- Plain `go test` works for every package. The `internal/reconciler` packages find the envtest binaries themselves but
  never download them, so a `finding envtest ... binaries` failure means they aren't installed yet: run `dev test` once.
- CI fails if `dev generate` produces a diff. Commit regenerated files with the change that caused them.
- Never hand-edit generated files (`*.pb.go`, `zz_generated.deepcopy.go`, CRDs, `config/rbac/role.yaml`, chart copies).
  The full list is in `CONTRIBUTING.md`.

## Package boundaries

- `internal/identity` owns client trust and tenancy: the root CA bundle, the denylist, the OIDC issuer registrations,
  reloading all three, and deriving the `Tenant` from a verified chain or bearer token. Its `doc.go` describes the model
  and how a server wires it up.
- `internal/apiserver` owns the gRPC server plumbing every API server shares: TLS, connection limits, the interceptor
  chain, `Policy` authorization, health and reflection, and the service account `CertificateSigner`. It hosts no
  services and makes no trust decisions; a `Plane` supplies those. `apiservertest` has its test helpers.
- `internal/controlplane` owns its server's `Plane` (auth, `policy`, services) and the service implementations. It
  consumes `identity` and `apiserver` through their exported APIs and shouldn't reimplement any trust logic.
- `internal/identity/identitytest` builds throwaway X.509 hierarchies and OIDC issuers for tests. Use it instead of
  hand-rolling certs or tokens.
- `internal/reconciler/<kind>` holds one reconciler package per API kind. Each one's `TestMain` calls
  `reconcilertest.Run` to get envtest and a manager, and registers its reconcilers in the setup callback.

## Security invariants

The control plane is multi-tenant, so treat these as hard rules. Changing any of them needs an explicit decision from a
maintainer, not a drive-by fix.

- The auth method fixes the principal kind. A service account authenticates with its client certificate, either over
  mTLS or as a service account assertion: a bearer JWT with `typ` `tmprl-sa+jwt`, signed by the leaf's key, carrying
  `[leaf, issuing CA]` in `x5c`. Every other bearer token is a user. Only the `typ` header decides which kind a bearer
  token is, and the token must then pass that kind's verifier in full. A request with a client certificate and any
  bearer token, or with neither, is rejected.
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
  checked at every TLS handshake and on every RPC authenticated by an assertion.
- Only `serviceaccounts.v1.ServiceAccountsService` mints service account identities, through
  `identity.CertificateIssuer`, which sets every identity field itself (a CSR only contributes its public key).
  `IssueCertificate` requires an account admin; `RenewCertificate` requires the service account itself and keeps its
  identity. Neither takes an account ID from the request, and both refuse identities the denylist blocks.
- Per-method access rules for tenant-scoped services live in `policy.MethodRules` (an `apiserver.Policy`) in
  `internal/controlplane/server.go`. A service listed there denies any method without a rule.
- For users, the account comes only from the issuer registration that matches the token's `iss`, never from a claim.
  Issuers are unique across all registrations.
- Account admin comes only from the claim the account's registration names. Global admin comes only from the platform
  issuer registration, which has no account; no customer issuer or claim can grant it.
- Roles live in `Tenant.Roles` and are checked with `Tenant.Is`. Global admin is its own role (`RoleGlobalAdmin`), never
  `RoleAdmin` plus an empty account ID, so a tenant missing its account fails closed instead of becoming a global admin.
- Every account ID, whether from a certificate, an issuer registration, or a request, must pass
  `identity.ValidateAccountID`. Account ID fields in protos must use the `(accounts.v1.account_id)` rule, which is kept
  in sync with it.
- Every verified chain must agree on the account.
- A reload failure keeps the last good roots, denylist, or issuers. Never fall back to "trust nothing" or "deny
  nothing".
- The health port (`apiserver.Server.HealthHandler`, `--health-bind-address`) is unauthenticated plain HTTP for load
  balancers and kubelet probes. It only reports liveness and readiness; never add routes that reveal tenant, trust, or
  request data, and never serve it on the gRPC port.
- Handlers get the caller's account from `identity.TenantFromContext`. Don't derive it from request fields.
- Tenant-scoped RPCs require an account (`identity.RequireAccount`), so a global admin can't reach a handler with an
  empty account ID. Services are tenant-scoped (`policy.Tenant`) unless listed otherwise in `policy` in
  `internal/controlplane/server.go`; `apiserver.Policy` documents how it's applied.
- The one exception is `accounts.v1.AccountsService`: its RPCs act on the account ID in the request, so the server
  requires a global admin for every RPC on it. Global-admin-only services are listed in `policy.GlobalAdminOnly` in
  `internal/controlplane/server.go`.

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

## Testing conventions

- Use `testify/require` only. No `assert`, no bare `t.Fatal`/`t.Errorf`.
- Table-driven tests with `t.Run` for input variations. Name subtests as behavior ("a corrupt denylist keeps the
  previous denylist").
- Test behavior where it lives: unit test a package directly, and keep cross-package tests to checking the wiring (for
  example, `controlplane` tests prove the trust hooks are installed; `identity` tests cover the trust rules).
- Proto validation rules are tested next to the proto (e.g. `dataplane/sites/v1/register_test.go`).
- Prefer `require.Eventually`/`require.Never` with short intervals over sleeps for anything asynchronous, and run
  concurrency-sensitive tests with `-race` (`dev test` does).
- Tests should test the public API and be in their own `_test` package.
- Tests should use t.Parallel() unless that would cause an issue
- Consider testing/synctest when testing concurrency

## Commits

- Conventional Commits: `type(scope): subject`, scope is usually the package (`controlplane`, `api`, `identity`). Leave
  out the scope when a change spans several areas.
- Subject at most 72 characters, imperative mood. Body wrapped at 72 that explains the problem and why this fix, for a
  reader who knows the codebase but not the context.
- Stage files explicitly; never `git add .` or `git add -A`.
