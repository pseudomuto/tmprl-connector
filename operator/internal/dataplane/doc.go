// Package dataplane is the operator's client for the data plane: it parses a
// site's credentials from its Secret, and sends heartbeats and renews the
// site's certificate over mTLS.
//
// The site's identity always comes from its certificate, never from what the
// operator sends, so the client only presents the certificate it's given.
package dataplane
