# 13. Login is served through the control plane's auth listener

- Status: Accepted
- Date: 2026-12-01

Recorded after the fact from the ctl design of 2026-12-01.

## Context

`ctl` signs users in through Dex (see [ADR-0003](0003-dex-is-the-identity-broker.md)). The browser has to reach Dex's
login pages and `/callback`, since the upstream identity provider redirects there, so Dex can't be fully hidden. We
want one public hostname that the CLI can derive everything from, and Dex's API never exposed.

## Decision

- The control plane gets its own HTTPS auth listener (`controlplane/internal/authhttp`, `auth.addr`) that serves a
  login discovery document and reverse-proxies only the allowlisted Dex login paths under `<url>/auth`. Dex has no
  ingress of its own, and its issuer is `<url>/auth`.
- The listener is unauthenticated and makes no trust decisions. It never serves Dex's gRPC API, the control plane's
  gRPC API, or anything revealing tenant, trust, or request data.
- It has its own certificate (publicly trusted in production), falling back to the serving certificate.
- How the control plane verifies tokens doesn't change: it accepts only Dex ID tokens.

## Alternatives considered

- **The CLI signs in at the customer's identity provider and the control plane token-exchanges at Dex.** Dex would
  face no browser, but Dex's token exchange needs the upstream token's audience to be the connector's client ID, a
  confidential web client the CLI can't use. Customers would have to register a second, native client.

## Consequences

- Users need only the control plane's URL; `ctl login --url` derives the issuer and endpoints.
- The control plane has a third listener (gRPC, health, auth) and proxies browser traffic to Dex.
- The allowlist must track the paths Dex's login flow needs; anything new it uses has to be added deliberately.
