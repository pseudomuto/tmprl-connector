// Package identitytest builds throwaway credentials for tests of the control
// plane's authentication.
//
// For mTLS it builds X.509 hierarchies that mirror the production layout:
// root -> issuing CA (pathlen 0, client auth only, no identity) -> client leaf
// (account ID and service account name in URI SANs), plus a server
// certificate issued directly by the root.
//
// For bearer tokens it runs OpenID Connect issuers (discovery plus a JWKS)
// over TLS and mints tokens signed by them, and signs service account
// assertions (SignAssertion) with a client certificate's key, including
// deliberately malformed ones (SignJWS).
package identitytest
