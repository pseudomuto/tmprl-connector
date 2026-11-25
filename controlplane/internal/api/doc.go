// Package api implements the control plane: the API server users
// call to manage accounts and issue service accounts' first certificates.
//
// It serves only users, authenticated by bearer tokens from registered OpenID
// Connect issuers. It never asks for client certificates and rejects service
// account assertions, so it works behind any TLS-terminating proxy. Service
// accounts, such as the operator, use the data plane instead.
//
// The service definitions live in controlplane/api/ as protobuf; this package
// wires the server (see NewServer) and implements the services. Module runs
// the server in an fx app, built from a loaded config.Config.
package api
