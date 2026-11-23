package identity

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type (
	// Tenant is the account a client belongs to, established by its mTLS
	// certificate chain.
	Tenant struct {
		// AccountID identifies the account. It comes from the
		// tmprl://accounts/<account-id> URI SAN on the client's account
		// intermediate.
		AccountID string

		// Admin reports whether the client may call admin-only APIs. It comes
		// only from a tmprl://roles/admin URI SAN on the client's account
		// intermediate, never from the leaf.
		Admin bool
	}

	tenantKey struct{}
)

// TenantFromContext returns the tenant of the client making the current RPC.
// It's set by Authenticate, so handlers on a server that installs Authenticate
// as its auth interceptor can rely on it being present.
func TenantFromContext(ctx context.Context) (Tenant, bool) {
	t, ok := ctx.Value(tenantKey{}).(Tenant)
	return t, ok
}

// Authenticate is the auth interceptor's AuthFunc: it derives the tenant from
// the connection's verified client certificate chain and stores it in the
// context.
func Authenticate(ctx context.Context) (context.Context, error) {
	t, err := TenantFromPeer(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, err.Error())
	}

	return withTenant(ctx, t), nil
}

// TenantFromPeer derives the tenant from the RPC's TLS connection. The TLS
// handshake has already enforced the chain rules (see
// TrustStore.VerifyConnection); this re-derives the account from the same
// verified chains.
func TenantFromPeer(ctx context.Context) (Tenant, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return Tenant{}, errors.New("no peer information on the connection")
	}

	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return Tenant{}, errors.New("connection is not using TLS")
	}

	return tenantFromChains(info.State.VerifiedChains)
}

// RequireAdmin returns nil if the RPC's tenant is an admin. Otherwise it
// returns a codes.PermissionDenied status error, or codes.Unauthenticated if
// the context has no tenant at all (Authenticate didn't run), so it fails
// closed if it's wired up without Authenticate.
func RequireAdmin(ctx context.Context) error {
	t, ok := TenantFromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "no authenticated tenant")
	}
	if !t.Admin {
		return status.Errorf(codes.PermissionDenied, "account %q is not an admin", t.AccountID)
	}
	return nil
}

func withTenant(ctx context.Context, t Tenant) context.Context {
	return context.WithValue(ctx, tenantKey{}, t)
}
