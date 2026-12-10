// Package temporalconn connects to a site's self-hosted Temporal frontend and
// its Prometheus with the credentials the site shares. Task binaries read
// those credentials from files the operator mounts (DirCredentials); the
// site health monitor reads them from a Secret (MapCredentials). Both go
// through here so there's one copy of the rules below.
//
// Targets come only from Config, never from the environment: proxy settings
// such as HTTPS_PROXY are ignored for both connections. A bearer token for
// the frontend is only sent over TLS. A Prometheus token is only sent to the
// configured https host, and redirects aren't followed, so the token never
// reaches another server. Credentials' contents are never logged.
//
// The adminpb subpackage mirrors the few messages of the Temporal server's
// AdminService that callers read; see the sitedetails package doc for why
// it's a mirror.
package temporalconn
