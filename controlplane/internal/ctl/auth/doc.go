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
// login's nonce) before it's returned.
//
// Session hands commands an ID token for a stored context. It refreshes one
// that expires within 30 seconds under the config file's lock, so concurrent
// ctl processes refresh once (Dex's refresh tokens are single use). When there
// is no refresh token, or Dex refuses the refresh with an OAuth error, it logs
// in again, or returns a LoginRequiredError when no one is there to log in.
// The login runs without the lock, which it would otherwise hold for as long
// as the user takes in the browser, and its token is saved under the lock
// afterward. Tokens are credentials: nothing here writes them to output or
// logs.
package auth
