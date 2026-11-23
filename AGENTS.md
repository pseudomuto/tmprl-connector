# Agent guide

Guidance for coding agents working in this repo. Read `.github/CONTRIBUTING.md` first: it covers setup, every `dev`
command, the project layout, and which files are generated. This file only adds what an agent needs on top of that.

## What this is

A Kubernetes operator (`cmd/operator`, `internal/reconciler`, `api/v1alpha1`) plus a multi-tenant gRPC control plane
(`cmd/server`, `internal/controlplane`) that sites register with. Clients are identified by mTLS (`internal/identity`).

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

- `internal/identity` owns client trust and tenancy: the root CA bundle, the intermediate denylist, reloading both, and
  deriving the `Tenant` from a verified chain. Its `doc.go` describes the model and how a server wires it up.
- `internal/controlplane` owns the gRPC server and services. It consumes `identity` through its exported API and
  shouldn't reimplement any trust logic.
- `internal/identity/identitytest` builds throwaway X.509 hierarchies for tests. Use it instead of hand-rolling certs.
- `internal/reconciler/<kind>` holds one reconciler package per API kind. Each one's `TestMain` calls
  `reconcilertest.Run` to get envtest and a manager, and registers its reconcilers in the setup callback.

## Security invariants

The control plane is multi-tenant, so treat these as hard rules. Changing any of them needs an explicit decision from a
maintainer, not a drive-by fix.

- A client chain must be exactly leaf -> account intermediate -> root. Leaves issued by the root are rejected.
- The account comes only from the intermediate's single `tmprl://accounts/<account-id>` URI SAN, never from the leaf.
- Every account ID, whether from a certificate or a request, must pass `identity.ValidateAccountID`. Account ID fields
  in protos must use the `(accounts.v1.account_id)` rule, which is kept in sync with it.
- Admin status comes only from the intermediate's `tmprl://roles/admin` URI SAN, never from the leaf. Unknown or
  malformed role URIs are rejected.
- Every verified chain must agree on the account and on admin status.
- A reload failure keeps the last good roots or denylist. Never fall back to "trust nothing" or "deny nothing".
- Handlers get the caller's account from `identity.TenantFromContext`. Don't derive it from request fields.
- The one exception is `accounts.v1.AccountsService`: its RPCs act on the account ID in the request, so the server
  requires an admin tenant for every RPC on it. Admin-only services are matched in `isAdminOnly` in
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
- Proto validation rules are tested next to the proto (e.g. `controlplane/sites/v1/register_test.go`).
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
