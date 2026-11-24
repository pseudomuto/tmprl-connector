// Package identitytest builds throwaway credentials for tests of the control
// plane's authentication.
//
// For mTLS it builds X.509 hierarchies that mirror the production layout:
// root -> account intermediate (pathlen 0, client auth only, account ID in a
// URI SAN) -> client leaf (service account name in a URI SAN), plus a server
// certificate issued directly by the root.
//
// For bearer tokens it runs OpenID Connect issuers (discovery plus a JWKS)
// over TLS and mints tokens signed by them.
package identitytest
