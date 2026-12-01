// Package ctl is the tmprl command line client for the control plane.
//
// NewCommand builds the command tree. The login, logout, use, and contexts
// commands manage the contexts file (see the config package); every other
// command calls the control plane's gRPC API as the user, through Env.conn,
// which resolves the context (--context, else the current one), builds an
// auth.Session for it, and dials. The session refreshes the ID token, or logs
// in again when someone is there to, so commands never handle tokens.
//
// Commands set no per-RPC deadline: the session's credentials may run an
// interactive browser login under the RPC's context, so the only bound is the
// context passed to Run (cancelled by a signal in main).
//
// printResult renders a response as a table, JSON, or YAML, chosen by the
// global -o flag.
package ctl
