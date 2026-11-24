// Package identity establishes who's calling the control plane: the account
// (tenant) they act for, their roles, and the principal behind the call.
//
// # Principals
//
// There are two kinds of credential, and the kind fixes the principal's
// kind:
//
//   - A client certificate makes the caller a service account
//     (PrincipalServiceAccount), such as the controller running in a
//     customer's cluster. It's presented over mTLS, or, where mTLS can't
//     reach the server (e.g. behind a TLS-terminating proxy), in a service
//     account assertion sent as a bearer token.
//   - Any other bearer token, from a registered OpenID Connect issuer, makes
//     the caller a user (PrincipalUser).
//
// A bearer token's typ header alone decides which it is: a typ of
// ServiceAccountAssertionType goes to the AssertionVerifier and anything else
// to the IssuerStore, and the token must then pass that verifier in full.
// A request that presents a client certificate and a bearer token is
// rejected, as is one with neither.
//
// # Service accounts
//
// Client certificates must chain leaf -> issuing CA -> root. We hold every
// key, so the leaf carries the identity: exactly one
// tmprl://accounts/<account-id> URI SAN and exactly one
// tmprl://service-accounts/<name> URI SAN. Intermediates carry no identity;
// one with any tmprl URI SAN (such as an old per-account intermediate or a
// role) is rejected outright, so it fails loudly instead of silently changing
// meaning.
//
// A service account assertion is a compact JWT the service account signs with
// its leaf's key. Its header carries the leaf and issuing CA in x5c, and
// AssertionVerifier gives that chain the same checks as a TLS client chain
// (the current roots, the shape and identity rules, and the denylist) before
// it checks the signature, with alg bound to the leaf's key type. Its aud must
// be the server's configured audience, it lives at most
// MaxAssertionLifetime, and its claims never carry identity. Assertions are
// checked on every RPC, so a denylist change applies to the next request.
//
// CertificateIssuer signs these leaves from a CSR. It sets every identity
// field itself, so a CSR can only contribute its public key; callers decide
// who may obtain which identity.
//
// Service accounts are never admins. The denylist revokes a certificate by
// fingerprint (a leaf or an issuing CA), a whole account, or one service
// account. Revoking by identity matters because service accounts renew their
// own certificates, so denying only one certificate's fingerprint wouldn't
// stop its renewals.
//
// # Users
//
// An IssuerStore registers the issuers whose tokens are accepted. Each
// account registers its own issuer, and the token's account is the one its
// issuer is registered to, never a claim in the token. Every account user
// holds RoleMember. A registration may name a claim (e.g. groups contains
// tmprl-owners) that also grants RoleAdmin, making the user an account admin;
// that only reaches their own account, so the account's identity provider
// decides it. Tenant.Is checks which roles a user holds.
//
// Global admins (RoleGlobalAdmin) manage the control plane itself. They
// come only from the separate platform issuer registration, which isn't tied
// to any account, so no customer's identity provider can grant global admin.
// Global admins have no AccountID: RequireGlobalAdmin guards admin-only
// services and RequireAccount keeps global admins out of tenant-scoped ones.
//
// # Wiring
//
// TrustStore runs during the TLS handshake. It supplies the current root CAs
// (ConfigForClient), rejects certificate chains that have the wrong shape or
// identity URIs or that the denylist blocks (VerifyConnection), and
// reloads the root bundle and denylist from disk (Run). IssuerStore reloads
// the issuers file the same way. In both, a reload that fails keeps the last
// good version.
//
// Authenticator.Authenticate runs per RPC as a gRPC auth interceptor. It
// derives the Tenant from the connection's verified chains, a service account
// assertion, or a user's bearer token and stores it in the context, where
// handlers read it with TenantFromContext.
//
// A typical server wires them together:
//
//	ts, err := identity.NewTrustStore(rootsFile, denyFile, logger)
//	// ...
//	issuers, err := identity.NewIssuerStore(issuersFile, nil, logger) // optional
//	// ...
//	assertions, err := identity.NewAssertionVerifier(ts, audience) // optional
//	// ...
//	base := &tls.Config{
//		// RequireAndVerifyClientCert if neither users' tokens nor assertions
//		// are accepted.
//		ClientAuth:       tls.VerifyClientCertIfGiven,
//		VerifyConnection: ts.VerifyConnection,
//		// ...
//	}
//	// Per-handshake config so reloaded root CAs apply to new connections.
//	tlsConfig := base.Clone()
//	tlsConfig.GetConfigForClient = ts.ConfigForClient(base)
//	go ts.Run(ctx, identity.DefaultTrustReloadInterval)
//	go issuers.Run(ctx, identity.DefaultTrustReloadInterval)
//
//	// nil for both: mTLS client certificates only
//	authn := identity.NewAuthenticator(issuers, assertions)
//	grpc.NewServer(
//		grpc.ChainUnaryInterceptor(auth.UnaryServerInterceptor(authn.Authenticate)),
//		grpc.ChainStreamInterceptor(auth.StreamServerInterceptor(authn.Authenticate)),
//	)
//
// Bearer tokens, assertions included, are checked when an RPC starts. A
// long-lived stream can outlive its token's expiry, bounded by how long the
// server keeps connections open.
package identity
