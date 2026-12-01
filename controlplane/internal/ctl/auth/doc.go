// Package auth logs ctl in to a control plane.
//
// Discover reads the control plane's discovery document (the Dex issuer and
// the gRPC address) from its auth endpoint. BrowserLogin then runs an OAuth
// authorization code flow with PKCE against that issuer as the account's
// public Dex client (dex.ClientID), with the redirect on a loopback listener:
// Dex accepts any http://localhost:<port> redirect for a public client with
// none registered. The listener binds 127.0.0.1 and [::1] on one port because
// browsers may resolve localhost to either.
//
// Every ID token is verified (issuer, signature, audience, expiry, and the
// login's nonce) before it's returned. Tokens are credentials: nothing here
// writes them to output or logs.
package auth
