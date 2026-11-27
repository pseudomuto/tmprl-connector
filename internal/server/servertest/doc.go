// Package servertest has helpers for testing API servers built on
// server: a throwaway PKI with its files on disk, a stand-in for the Dex
// broker and the tokens it mints, running a server and dialing it for the
// duration of a test, and inspecting the certificates servers issue.
package servertest
