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
//     CreateConnector picks a random suffix; PutConnector takes a fixed ID,
//     such as the platform's platform.bootstrap, and creates or replaces it.
//   - A connector's config is Dex's OIDC connector config plus a "tmprl"
//     block holding the account's role mapping (role claims and whether one
//     is required). Dex ignores keys it doesn't know.
//
// That makes Dex's storage trust data: it decides which account a token
// belongs to and which roles it grants. Dial reaches the API over mTLS with
// a client certificate from a CA dedicated to Dex's API, since Dex checks the
// chain but not the name, so any certificate that CA signs can manage every
// account's providers. Dial also refuses a Dex older than MinVersion, or a
// pre-release, because earlier versions let token exchange bypass a client's
// allowedConnectors.
//
// The config is always built from ConnectorSpec, never passed through from a
// caller, so only fields this package names reach Dex. Every write validates
// the spec and checks that the issuer's host resolves only to public
// addresses (unless Config.AllowedPrivateHosts lists it), because Dex
// fetches whatever issuer it's given and has no such guard of its own. The
// check can't stop DNS rebinding; an egress NetworkPolicy on Dex does. An
// issuer on Dex's own hosts (Config.Issuer's or Config.WebURL's) is refused
// even when it's listed, so Dex is never federated to itself. Reads
// fail closed: a connector whose tmprl block can't be decoded is an error,
// never a connector with default roles.
//
// Client.Registrations reads every account's client and connectors for
// identity.BrokerVerifier, and NewSource wraps it as an identity.BrokerSource
// that drops accounts that aren't active, so deleting an account stops its
// users from signing in. A load is all or nothing: a client or connector the
// control plane didn't create fails it, so out-of-band edits to Dex are
// loud. The exceptions are Config.IgnoredConnectors, Dex's own deployment
// connectors such as its placeholder "local" one, which are skipped. There's
// no default, and an ID shaped like an account's connector ID is refused, so
// a typo can't hide a real connector.
package dex
