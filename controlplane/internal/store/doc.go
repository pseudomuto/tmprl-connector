// Package store is the control plane's system of record, in Postgres.
//
// Only the control plane talks to the database; the data plane reaches
// control plane data through its APIs. The schema lives in controlplane/db
// (see that package for how migrations are authored). The server never
// migrates on its own: an operator runs `controlplane migrate up` (the Helm
// chart does this in a pre-upgrade hook), and the server refuses to start
// while CheckSchema reports the database is behind.
//
// Open a Store directly, or add one to an fx app with Module, which takes
// its URL from the app's config and closes it when the app stops.
//
// Identity providers (the OIDC issuers whose tokens identify an account's
// users) are stored per account; an issuer and audience pair is unique across
// all of them.
//
// Store methods return ErrNotFound and the other sentinel errors here so
// callers can map them to API errors; everything else is an internal failure.
package store
