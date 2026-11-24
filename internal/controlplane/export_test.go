package controlplane

import "time"

// Test-only access to internals that have no public seam. Tests live in
// controlplane_test and use these instead.

// RecoveryHandler exposes the panic recovery handler. The server only hosts
// real services, so there's no public way to make a handler panic.
var RecoveryHandler = recoveryHandler

// AuthorizeStream exposes the streaming authorization check. No control plane
// service has a streaming RPC yet, so there's no public way to reach it.
var AuthorizeStream = authorizeStream

// NewServerWithConnectionAge is NewServer with MaxConnectionAge and its grace
// period overridden, so tests can watch connections age out quickly. The
// limits aren't configurable outside tests yet.
func NewServerWithConnectionAge(cfg Config, age, grace time.Duration) (*Server, error) {
	tr := defaultTransport()
	tr.keepalive.MaxConnectionAge = age
	tr.keepalive.MaxConnectionAgeGrace = grace
	return newServer(cfg, tr)
}
