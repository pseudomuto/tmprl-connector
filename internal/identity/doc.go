// Package identity establishes which tenant (account) a client belongs to,
// based on its mTLS client certificate.
//
// Client certificates must chain leaf -> account intermediate -> root. We issue
// the intermediates, and each one carries the account's identity as a single
// tmprl://accounts/<account-id> URI SAN. Since the account comes from the
// intermediate rather than the leaf, whoever holds a leaf can't claim to be a
// different account.
//
// An intermediate may also carry a tmprl://roles/admin URI SAN, which makes
// its account an admin (Tenant.Admin). Like the account, admin status comes
// only from the intermediate, so it's granted when we issue one and revoked
// with the denylist. RequireAdmin checks it for admin-only APIs.
//
// The package has two halves:
//
//   - TrustStore runs during the TLS handshake. It supplies the current root
//     CAs (ConfigForClient), rejects chains that have the wrong shape, lack a
//     valid account URI, have a malformed or unknown role URI, or pass through
//     a denied intermediate
//     (VerifyConnection), and reloads the root bundle and denylist from disk
//     (Run).
//   - Authenticate runs per RPC as a gRPC auth interceptor. It re-derives the
//     Tenant from the connection's verified chains and stores it in the
//     context, where handlers read it with TenantFromContext.
//
// A typical server wires both:
//
//	ts, err := identity.NewTrustStore(rootsFile, denyFile, logger)
//	// ...
//	base := &tls.Config{
//		ClientAuth:       tls.RequireAndVerifyClientCert,
//		VerifyConnection: ts.VerifyConnection,
//		// ...
//	}
//	// Per-handshake config so reloaded root CAs apply to new connections.
//	tlsConfig := base.Clone()
//	tlsConfig.GetConfigForClient = ts.ConfigForClient(base)
//	go ts.Run(ctx, identity.DefaultTrustReloadInterval)
//
//	grpc.NewServer(
//		grpc.ChainUnaryInterceptor(auth.UnaryServerInterceptor(identity.Authenticate)),
//		grpc.ChainStreamInterceptor(auth.StreamServerInterceptor(identity.Authenticate)),
//	)
package identity
