// Package identity establishes who's calling the control plane: the account
// (tenant) they act for, their roles, and the principal behind the call.
//
// # Principals
//
// There are two ways to authenticate, and the method fixes the principal's
// kind:
//
//   - An mTLS client certificate makes the caller a service account
//     (PrincipalServiceAccount), such as the controller running in a
//     customer's cluster.
//   - A bearer token from a registered OpenID Connect issuer makes the caller
//     a user (PrincipalUser).
//
// A request that presents both is rejected, as is one with neither.
//
// # Service accounts
//
// Client certificates must chain leaf -> account intermediate -> root. We
// issue the intermediates, and each one carries the account's identity as a
// single tmprl://accounts/<account-id> URI SAN. Since the account comes from
// the intermediate rather than the leaf, whoever holds a leaf can't claim to
// be a different account. The leaf names its service account with a single
// tmprl://service-accounts/<name> URI SAN; whoever signs leaves chooses that
// name, so it's for attribution only.
//
// Service accounts are never admins. An intermediate with a tmprl://roles/...
// URI SAN is rejected outright, so one issued under the old model fails
// loudly instead of silently losing access.
//
// # Users
//
// An IssuerStore registers the issuers whose tokens are accepted. Each
// account registers its own issuer, and the token's account is the one its
// issuer is registered to, never a claim in the token. A registration may
// name a claim (e.g. groups contains tmprl-owners) that makes a user an
// account admin (Tenant.AccountAdmin); that only reaches their own account,
// so the account's identity provider decides it.
//
// Global admins (Tenant.GlobalAdmin) manage the control plane itself. They
// come only from the separate platform issuer registration, which isn't tied
// to any account, so no customer's identity provider can grant global admin.
// Global admins have no AccountID: RequireGlobalAdmin guards admin-only
// services and RequireAccount keeps global admins out of tenant-scoped ones.
//
// # Wiring
//
// TrustStore runs during the TLS handshake. It supplies the current root CAs
// (ConfigForClient), rejects certificate chains that have the wrong shape or
// identity URIs or pass through a denied intermediate (VerifyConnection), and
// reloads the root bundle and denylist from disk (Run). IssuerStore reloads
// the issuers file the same way. In both, a reload that fails keeps the last
// good version.
//
// Authenticator.Authenticate runs per RPC as a gRPC auth interceptor. It
// derives the Tenant from the connection's verified chains or the bearer
// token and stores it in the context, where handlers read it with
// TenantFromContext.
//
// A typical server wires them together:
//
//	ts, err := identity.NewTrustStore(rootsFile, denyFile, logger)
//	// ...
//	issuers, err := identity.NewIssuerStore(issuersFile, nil, logger) // optional
//	// ...
//	base := &tls.Config{
//		// RequireAndVerifyClientCert if bearer tokens aren't accepted.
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
//	authn := identity.NewAuthenticator(issuers) // nil issuers: certificates only
//	grpc.NewServer(
//		grpc.ChainUnaryInterceptor(auth.UnaryServerInterceptor(authn.Authenticate)),
//		grpc.ChainStreamInterceptor(auth.StreamServerInterceptor(authn.Authenticate)),
//	)
//
// Bearer tokens are checked when an RPC starts. A long-lived stream can
// outlive its token's expiry, bounded by how long the server keeps
// connections open.
package identity
