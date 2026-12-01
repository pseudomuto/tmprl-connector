// Package client dials the control plane's gRPC API for ctl.
//
// Dial sets up TLS 1.3 and attaches a login session's credentials to every
// RPC. Its unary interceptor validates each request against the protovalidate
// rules compiled into the generated messages before anything is sent, so bad
// input fails without a round trip and, because per-RPC credentials run after
// interceptors, without prompting for a login. The server stays the authority;
// this check only fails sooner.
//
// Describe turns an RPC error into a message for the terminal, with a hint for
// the failures a user can act on.
package client
