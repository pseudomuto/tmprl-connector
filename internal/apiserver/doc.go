// Package apiserver is the gRPC server plumbing shared by the API servers:
// TLS, connection limits, the interceptor chain (tenant logging, panic
// recovery, authentication, authorization, request validation), health and
// reflection, the unauthenticated HTTP health handler, and the service
// account certificate signer.
//
// It hosts no business services and makes no trust decisions of its own. A
// Plane supplies those: its TLS client auth mode and trust store, its
// identity.Authenticator, its authorization Policy, and the services it
// registers. New checks that a plane's parts fit together, so a server can't
// be wired to verify client certificates without a trust store, or to have a
// trust store it never consults.
package apiserver
