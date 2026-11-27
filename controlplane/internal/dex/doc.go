// Package dex manages accounts' identity providers in Dex, the OIDC broker
// the control plane trusts for users, over Dex's gRPC API.
//
// Dex holds all of it; the control plane keeps no copy:
//
//   - Each account has one Dex client, ClientID(accountID), whose
//     allowedConnectors lists exactly that account's connectors. A client
//     exists only while its account has a connector, because Dex treats an
//     empty list as "every connector".
//   - Each connector is one upstream identity provider. Its ID is
//     ConnectorID(accountID, suffix), so the prefix names the account.
//   - A connector's config is Dex's OIDC connector config plus a "tmprl"
//     block holding the account's role mapping (role claims and whether one
//     is required). Dex ignores keys it doesn't know.
//
// The config is always built from ConnectorSpec, never passed through from a
// caller, so only fields this package names reach Dex. Every write validates
// the spec and checks that the issuer's host resolves only to public
// addresses, because Dex fetches whatever issuer it's given and has no such
// guard of its own. Reads fail closed: a connector whose tmprl block can't be
// decoded is an error, never a connector with default roles.
package dex
