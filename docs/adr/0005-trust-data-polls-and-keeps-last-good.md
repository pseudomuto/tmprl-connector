# 5. Trust data reloads by polling and keeps the last good state

- Status: Accepted
- Date: 2026-11-25

Recorded after the fact from the designs of 2026-11-25 and 2026-11-26, and commit `73a394a`.

## Context

Authentication depends on data that changes at runtime: the root CA bundle, the denylist, and the identity provider
registrations (now in Dex, see [ADR-0003](0003-dex-is-the-identity-broker.md)). Each request needs a current answer, but
the place that data lives can be briefly unavailable or hold a bad edit.

## Decision

- Trust data is loaded in the background, on an interval, and cached in memory. Requests read the cache and never call
  the source. Registrations come through a source interface (`BrokerSource`, implemented by `dex.NewSource`), so
  `internal/identity` stays free of Dex and database code.
- A load is all or nothing, and a failed reload keeps the last good roots, denylist, or registrations. We never fall
  back to "trust nothing" or "deny nothing".
- A write through the control plane reloads the replica that took it right away; other replicas catch up on their next
  poll.

## Alternatives considered

- **Polling plus Postgres `LISTEN/NOTIFY`.** Faster propagation, more moving parts. Can be added later.
- **Looking up the source on every request.** A blip in the source becomes an authentication outage, and there's no last
  good state to keep.

## Consequences

- An outage of Dex or a bad file doesn't take authentication down.
- Changes, including revocations through the denylist, take up to one poll interval to reach every replica.
- One bad entry blocks every reload until it's fixed, so writes are validated before they reach the source.
