# 2. One principal kind per plane

- Status: Accepted
- Date: 2026-11-24

Recorded after the fact from commit `17a373b` (the plane split) and the sites design of 2026-11-30.

## Context

One API server served both users (OIDC bearer tokens) and workloads (client certificates or assertions). Every
user-facing API inherited the client certificate handling, the operator-facing APIs shared a port and trust
configuration with admin ones, and a users-only API was safe only because of a single `tls.Config` field.

## Decision

We run two servers, and each accepts exactly one kind of caller:

- The control plane serves only users. It authenticates with `identity.NewUserAuthenticator`, which rejects
  certificates and assertions outright, and its TLS config is `tls.NoClientCert`, so it never derives identity from a
  client certificate and works behind any L7 proxy.
- The data plane serves only sites. It authenticates with `identity.NewSiteAuthenticator`, which rejects user tokens,
  and requires a client certificate (or an assertion, see [ADR-0006](0006-site-identity-lives-in-the-leaf-certificate.md)).

`server.New` enforces the TLS side, and a service and its protos belong to exactly one plane. New ways of
authenticating fit within a plane's principal kind; they don't add a second one. The detailed rules are in
`AGENTS.md`'s security invariants.

## Alternatives considered

- **One server with mixed auth.** What we had. Every API carried both trust paths, and keeping users out of
  workload APIs (and the reverse) hung on configuration rather than on which authenticator a server runs.
- **A one-time join token the operator redeems for its first certificate** (sites design). Rejected because it needs
  a new kind of caller on one of the planes; the admin's token on the control plane issues the first certificate
  instead.

## Consequences

- Each plane's attack surface is one authenticator and one TLS mode, and the control plane can sit behind any proxy.
- Both planes can mint site certificates (`server.CertificateSigner`), so both can be given the issuing CA key, and
  the control plane loads the denylist on its own (`identity.Denylist`) to refuse revoked identities.
- Two binaries, images, and ports to deploy.
- Anything that wants both kinds of caller (a user acting on a site's behalf, say) has to be designed around this,
  not bolted on.
