// Package api implements the control plane: the API server users
// call to manage accounts and their identity providers, and to issue service
// accounts' first certificates.
//
// It serves only users, authenticated by ID tokens from the Dex broker
// (identity.BrokerVerifier). It never asks for client certificates and
// rejects service account assertions, so it works behind any
// TLS-terminating proxy. Service accounts, such as the operator, use the data
// plane instead.
//
// Accounts' identity providers are Dex connectors. The identity services
// manage them through the dex package, holding the account's lock
// (store.WithAccount) for every write, and reload this replica's verifier
// afterwards so the change applies right away; other replicas pick it up on
// their next periodic reload. NewServer refuses to start unless the platform
// account is bootstrapped and has a client in Dex, so someone can always
// become a global admin.
//
// The service definitions live in controlplane/api/ as protobuf; this package
// wires the server (see NewServer) and implements the services. Module runs
// the server in an fx app, built from a loaded config.Config.
package api
