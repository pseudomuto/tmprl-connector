// Package api implements the data plane: the API server sites, such as the
// operator in a customer's cluster, connect to.
//
// It serves only sites. They authenticate with their client
// certificate, either over mTLS or, where mTLS can't reach the server (e.g.
// behind a TLS-terminating proxy), as a site assertion. Users'
// bearer tokens are never accepted. Users manage accounts and issue a site's
// first certificate through the control plane instead.
//
// Sites send heartbeats (StatusService), which return the tasks to run and
// the ones to cancel, report on those tasks (TaskReportsService), and renew
// their certificates (CertificatesService). Heartbeats and reports go to
// Temporal workflows the control plane's worker runs; the data plane never
// talks to the control plane's database.
//
// The service definitions live in dataplane/api/ as protobuf; this package
// wires the server (see NewServer) and implements the services.
package api
