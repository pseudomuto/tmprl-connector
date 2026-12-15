// Package pki generates the certificate authority each managed Temporal
// cluster uses and issues the cluster's TLS leaves from it (frontend server,
// internode, and clients such as the UI).
//
// This is not site identity: nothing here carries a tmprl:// URI or touches
// internal/identity. A CA signs leaves only (its path length is zero), the
// operator holds its key, and a leaf is reissued when CA.Signed says it is no
// longer valid. Every function takes the current time so callers and tests
// control it.
package pki
