# 6. Site identity lives in the leaf certificate, whose key never leaves the customer

- Status: Accepted
- Date: 2026-11-24

Recorded after the fact from commits `45042ed` (leaf identity) and `2a07323` (assertions), and the sites design of
2026-11-30.

## Context

The operator in a customer's cluster calls the data plane as a site (see
[ADR-0002](0002-one-principal-kind-per-plane.md)). We need to know which account and site a call comes from, revoke
one site or a whole account, and get a site its first certificate without ever handling its private key.

## Decision

- **Chain shape:** leaf -> issuing CA -> root, exactly. We hold every CA key, so there's no per-account intermediate:
  it made revocation all or nothing per account and meant a key per account to handle.
- **Identity only on the leaf:** exactly one `tmprl://accounts/<account-id>` and one `tmprl://sites/<id>` URI SAN.
  Intermediates carry no identity, and one with any `tmprl://` URI is rejected, so an old per-account intermediate
  fails loudly instead of changing meaning. Certificates never grant roles.
- **Revocation** is the denylist: fingerprints, `account <id>`, or `site <account-id>/<id>`. Identity entries are what
  stop a revoked site from renewing.
- **Issuance** goes only through `identity.CertificateIssuer`, which sets every identity field itself; a CSR
  contributes only its public key. The first certificate comes from the control plane
  (`SitesService.IssueCertificate`, an account admin's token, for a site that exists in their account); renewals come
  from the data plane (`CertificatesService.Renew`, the site itself, keeping its identity).
- **Keys stay with the customer:** the admin generates the key and CSR locally and writes the Secret the operator
  reads. The control plane never generates or stores a site's private key.
- **Assertions:** a site may present its certificate as a short-lived signed JWT instead of over mTLS, because
  TLS-terminating L7 load balancers (GKE Gateway, AWS ALB) hide the client certificate. The assertion's chain gets
  exactly the checks a TLS client chain gets, its `typ` alone picks the verifier, and it's checked on every RPC.

`AGENTS.md`'s security invariants have the full rules.

## Alternatives considered

- **A per-account intermediate holding the account ID** (until 2026-11-24). Replaced for the reasons above.
- **A separate `tmprl://sites/<id>` SAN next to the service account one.** Two identity fields to keep consistent for
  no benefit; service accounts existed only for sites, so the SAN was renamed instead.
- **The operator generates its key in-cluster and an admin approves its CSR.** The key never leaves the cluster, but
  it needs a "waiting for a certificate" state and a CLI that talks to both the cluster and the control plane. Can be
  added later with no server change.
- **A one-time join token.** A new kind of caller (see ADR-0002).

## Consequences

- One issuing CA key signs every site's certificate, and each plane that serves a minting service holds it.
- Revoking an account or a site is a denylist entry, and identity entries also block renewal.
- The admin handles the site's private key once, on their own machine.
- Assertions make client certificates optional at the handshake when enabled, so every RPC must authenticate one way
  or the other; a request with both, or neither, is rejected.
