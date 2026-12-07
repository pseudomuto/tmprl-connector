# 4. Global admin comes only from the platform account

- Status: Accepted
- Date: 2026-11-25

Recorded after the fact from the design of 2026-11-25 and the change of 2026-11-24 that it built on.

## Context

Some APIs (`accounts.v1.AccountsService` and the other global-admin-only services) act on any account named in the
request, so whoever may call them can reach every customer. A customer's identity provider controls its own claims,
so nothing a customer's provider can mint may grant that.

## Decision

- Global admin is an admin role on the platform account's identity providers (`identity.PlatformAccountID`), and
  nothing else. `BrokerVerifier.Verify` sets `RoleGlobalAdmin` only for `RoleAdmin` on the platform account. It's its
  own role, checked with `Tenant.Is`, and never inferred from `RoleAdmin` alone.
- Account admin comes from role claims the account's own provider names. It only reaches that account, so it's safe
  for the customer's provider to decide it.
- Certificates never grant roles. A certificate identifies a workload (a site), never an admin.
- The platform account is an ordinary, bootstrapped account with a reserved ID. It can't be deleted, its last
  provider with an admin role claim can't be removed or lose that claim, and the server won't start without its Dex
  client. Global admins' tenant is the platform account, so tenant-scoped services work for them, scoped to it.

## Alternatives considered

- **A `tmprl://roles/admin` URI SAN on an account's intermediate certificate** (until 2026-11-24). Replaced because
  certificates exist for workloads (the operator in a customer's cluster), so a certificate is never an admin.
- **A separate platform issuer registration with no account** (2026-11-24). Replaced by the platform account so
  platform users are ordinary tenants, with roles inside it, and fail-closed on an empty account still holds.
- **Admin from a claim on any account's tokens.** Rejected: a customer controls its own provider's claims.

## Consequences

- Granting or revoking global admin is managing the platform account's providers and their role claims.
- Someone can always become a global admin, because the last admin-granting platform provider is protected.
- New services that act across accounts go in the control plane's `policy.GlobalAdminOnly`; everything else is
  tenant-scoped.
