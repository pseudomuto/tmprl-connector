// Package authhttp builds the control plane's unauthenticated HTTPS handler
// for logging in.
//
// Dex has no ingress of its own. A user's browser and the ctl CLI reach it
// through this handler, which serves two things:
//
//   - DiscoveryPath, a small JSON document (Discovery) telling the CLI the
//     issuer to log in with and the gRPC address to call afterwards.
//   - A reverse proxy to Dex for only the web paths a login needs, under
//     Dex's issuer path, /auth: the OIDC discovery document, the signing
//     keys, the authorization, callback and token endpoints, and Dex's
//     static assets and theme.
//
// The surface is public and unauthenticated, so everything else is refused
// before it can reach Dex: other Dex endpoints (userinfo, introspection,
// the device flow, health), Dex's gRPC API, and anything outside /auth.
// Dex's own endpoints are protected by its protocol, but they are none of
// the internet's business, and the fewer it can reach the less there is to
// get wrong. Methods other than GET, HEAD and POST get a 405, and request
// bodies are capped at 64 KiB.
//
// Dex's approval page, /auth/approval, isn't proxied, so Dex must run with
// oauth2.skipApprovalScreen: true. Otherwise a login that reaches the
// approval step gets a 404.
//
// Paths are matched exactly as received, and a request whose path has an
// encoded form (a non-empty RawPath) or that path.Clean would change is
// refused with a 404. Otherwise something like /auth/static/%2e%2e/userinfo
// could pass the prefix check here and be resolved to /auth/userinfo by Dex.
package authhttp
