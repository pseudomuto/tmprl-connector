# 3. Dex is the identity broker and the only identity provider store

- Status: Accepted
- Date: 2026-11-26

Recorded after the fact from the design of 2026-11-26.

## Context

The control plane trusted each customer's OIDC issuer directly. Accounts registered `(issuer, audience)` pairs in
Postgres, and the control plane fetched every customer's discovery document and keys itself. That needed an SSRF guard
on every fetch, rules for issuers shared between accounts, and it limited customers to OIDC.

## Decision

[Dex](https://dexidp.io) sits in front of every customer identity provider, and the control plane trusts exactly one
issuer: Dex.

- Dex is the only store for identity providers. Each account is a Dex client (`acct-<account-id>`) whose
  `allowedConnectors` are the account's connectors (`<account-id>.<suffix>`), and our role mapping lives under a `tmprl`
  key in each connector's config. There's no identity provider table.
- A token's account comes only from the client in its single `aud`, and its connector must be one that client allows and
  the account owns.
- Only the control plane writes Dex, through `controlplane/internal/dex`, over Dex's gRPC API with mTLS and a client CA
  dedicated to it. Every write is validated first, and the connector config is built from `dex.ConnectorSpec`.
- Upstream connectors are OIDC only for now; specs use a `oneof` so others can be added.
- Dex must be at least `dex.MinVersion`, since earlier versions let token exchange bypass `allowedConnectors`.

`AGENTS.md`'s security invariants have the full set of rules.

## Alternatives considered

- **Keep trusting customer issuers directly** (the design of 2026-11-25, providers in Postgres). Replaced for the
  reasons in Context.
- **Postgres is the source of truth and a reconciler pushes it to Dex.** Two stores that can drift, and we'd hold
  upstream client secrets too.
- **Dex holds connectors and a `role_claims` table holds roles.** Still two stores, and a missing row would fail open
  unless guarded.
- **Canonical group names (`tmprl:admin`) mapped inside Dex.** Dex can't rename groups, only add a prefix or suffix.
- **One shared client, account taken from `federated_claims.connector_id` alone.** The login page would list every
  customer's identity provider, and there'd be no `aud` check.

## Consequences

- Dex's storage is trust data: it decides which account a token belongs to and which roles it grants. Its API port and
  its egress need NetworkPolicies, which belong to Dex's deployment.
- Dex has no compare-and-swap, so writes for an account are serialized under the account's row lock
  (`store.WithAccount`).
- Loads are all or nothing, so anything edited in Dex out of band can stop every account's providers from reloading.
- Dex fetches customer issuers and has no address guard of its own, so the control plane checks every issuer before
  writing it.
- A connector can point at another account's identity provider, but it needs that provider's client secret and only lets
  its users into the connector's own account.
