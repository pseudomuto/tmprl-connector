// Package dataplane implements the data plane: the API server service
// accounts, such as the operator in a customer's cluster, connect to.
//
// It serves only service accounts. They authenticate with their client
// certificate, either over mTLS or, where mTLS can't reach the server (e.g.
// behind a TLS-terminating proxy), as a service account assertion. Users'
// bearer tokens are never accepted. Users manage accounts and issue a service
// account's first certificate through the control plane instead.
//
// The service definitions live in dataplane/ as protobuf; this package wires
// the server (see NewServer) and implements the services.
package dataplane
