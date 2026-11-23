// Package identity establishes which tenant (org) a client belongs to, based on
// its mTLS client certificate.
//
// Client certificates must chain leaf -> org intermediate -> root. We issue the
// intermediates, and each one carries the org's identity as a single
// tmprl://orgs/<org-id> URI SAN. Since the org comes from the intermediate
// rather than the leaf, whoever holds a leaf can't claim to be a different org.
//
// The package has two halves:
//
//   - TrustStore runs during the TLS handshake. It supplies the current root
//     CAs (ConfigForClient), rejects chains that have the wrong shape, lack a
//     valid org URI, or pass through a denied intermediate (VerifyConnection),
//     and reloads the root bundle and denylist from disk (Run).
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
