// Package store is the control plane's system of record, in Postgres.
//
// Only the control plane talks to the database; the data plane reaches
// control plane data through its APIs. The schema lives in controlplane/db
// (see that package for how migrations are authored). The server never
// migrates on its own: an operator runs `controlplane migrate up` (the Helm
// chart does this in a pre-upgrade hook), and the server refuses to start
// while CheckSchema reports the database is behind.
//
// The store holds accounts. Accounts' identity providers live in the Dex
// broker (see the dex package), but the account row is still what serializes
// changes to them: WithAccount runs a function while holding the account's
// row lock, and every write to an account's providers runs inside it.
// ListActiveAccountIDs tells the broker's registration source which accounts
// may still sign in.
//
// Open a Store directly, or add one to an fx app with Module, which takes
// its URL from the app's config and closes it when the app stops.
//
// Store methods return ErrNotFound and the other sentinel errors here so
// callers can map them to API errors; everything else is an internal failure.
package store
