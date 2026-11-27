package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// Principal kinds. The auth method fixes the kind: a client certificate, over
// mTLS or in a service account assertion, is always a service account, and
// any other bearer token always identifies a user.
const (
	// PrincipalServiceAccount is a workload, such as the controller in a
	// customer's cluster, authenticated by its client certificate: over mTLS,
	// or as a service account assertion (see AssertionVerifier).
	PrincipalServiceAccount PrincipalKind = "service-account"

	// PrincipalUser is a person, authenticated by a bearer token from an
	// identity provider.
	PrincipalUser PrincipalKind = "user"
)

// Roles a tenant can hold. Each is a single bit, so a Role value can also be
// a set of them (see Tenant.Roles). Only users' tokens grant roles; service
// accounts never hold any.
const (
	// RoleMember is held by every user of an account.
	RoleMember Role = 1 << iota

	// RoleAdmin makes a user an admin (owner) of Tenant.AccountID. It comes
	// only from a role claim on the issuer registration the token matched.
	RoleAdmin

	// RoleGlobalAdmin lets a user manage the control plane itself, such as
	// calling AccountsService. It comes only from admin on the platform
	// account's providers: IssuerStore.Verify sets it for a user holding
	// RoleAdmin on PlatformAccountID, and no role claim can grant it. It's
	// separate from RoleAdmin so that admin of a customer account can never
	// be mistaken for admin of the platform.
	RoleGlobalAdmin
)

type (
	// Tenant is who's making an RPC: the account they act for, their roles,
	// and the principal (service account or user) behind the call.
	Tenant struct {
		// AccountID identifies the account. For a service account it comes
		// from the tmprl://accounts/<account-id> URI SAN on the client's
		// leaf certificate; for a user, from the account the issuer
		// registration their token matched belongs to. Global admins belong
		// to PlatformAccountID. It's never empty for an authenticated
		// tenant, and checks fail closed if it is.
		AccountID string

		// Roles is the set of roles the principal holds. Check it with Is.
		Roles Role

		// Principal identifies who made the call, for attribution. It's
		// never used for authorization.
		Principal Principal
	}

	// Principal is the identity behind an RPC. Its Name is only unique
	// within an account, so record it alongside Tenant.AccountID.
	Principal struct {
		// Kind is what sort of principal this is.
		Kind PrincipalKind

		// Name identifies the principal. For a service account it's the name
		// from the leaf's tmprl://service-accounts/<name> URI SAN; for a user
		// it's the token's subject.
		Name string

		// Email is the user's email address, when their token has one. It's
		// always empty for service accounts.
		Email string
	}

	// PrincipalKind distinguishes service accounts from users.
	PrincipalKind string

	// Role is a role, or a set of roles combined with |.
	Role uint8

	// UserTokenVerifier verifies a user's bearer token and returns the
	// tenant it identifies. IssuerStore and BrokerVerifier implement it.
	UserTokenVerifier interface {
		Verify(ctx context.Context, rawToken string) (Tenant, error)
	}

	// Authenticator identifies the caller of each RPC from its client
	// certificate or bearer token.
	Authenticator struct {
		tokens       UserTokenVerifier  // nil when user tokens aren't accepted
		assertions   *AssertionVerifier // nil when assertions aren't accepted
		certificates bool               // whether verified client chains are accepted
		logger       logr.Logger
	}

	// authError is a rejection whose public message is safe to return to
	// the caller. The cause, which may hold anything an identity provider
	// or client sent, is only logged.
	authError struct {
		public string
		cause  error
	}

	tenantKey struct{}
)

// TenantFromContext returns the tenant of the client making the current RPC.
// It's set by Authenticator.Authenticate, so handlers on a server that
// installs it as the auth interceptor can rely on it being present.
func TenantFromContext(ctx context.Context) (Tenant, bool) {
	t, ok := ctx.Value(tenantKey{}).(Tenant)
	return t, ok
}

// NewUserAuthenticator returns an Authenticator that accepts only users:
// bearer tokens that tokens verifies. It rejects any verified client
// certificate chain and any service account assertion, so a server that
// serves only users stays that way even if its TLS config were changed to
// request client certificates. Rejections are logged to logger at V(1).
func NewUserAuthenticator(tokens UserTokenVerifier, logger logr.Logger) *Authenticator {
	return &Authenticator{tokens: tokens, logger: logger}
}

// NewServiceAccountAuthenticator returns an Authenticator that accepts only
// service accounts: client certificates over mTLS and, when assertions isn't
// nil, service account assertions. It rejects users' bearer tokens.
// Rejections are logged to logger at V(1).
func NewServiceAccountAuthenticator(assertions *AssertionVerifier, logger logr.Logger) *Authenticator {
	return &Authenticator{assertions: assertions, certificates: true, logger: logger}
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

// Is reports whether the tenant holds every role in r. It's false when r is
// empty, so a missing role check fails closed.
func (t Tenant) Is(r Role) bool {
	return r != 0 && t.Roles&r == r
}

// String returns the role names joined with "|", e.g. "member|admin". Bits
// that aren't a known role are shown in hex rather than dropped.
func (r Role) String() string {
	names := []struct {
		role Role
		name string
	}{
		{RoleMember, "member"},
		{RoleAdmin, "admin"},
		{RoleGlobalAdmin, "globalAdmin"},
	}

	var parts []string
	for _, n := range names {
		if r&n.role != 0 {
			parts = append(parts, n.name)
			r &^= n.role
		}
	}

	if r != 0 {
		parts = append(parts, fmt.Sprintf("%#x", uint8(r)))
	}

	return strings.Join(parts, "|")
}

// Authenticate is the auth interceptor's AuthFunc. It identifies the caller
// and stores the Tenant in the context:
//
//   - A verified client certificate chain makes the caller a service account
//     (see TenantFromPeer).
//   - Otherwise an "authorization: Bearer <token>" header is required. Its
//     typ header alone decides how it's verified: a token whose typ is
//     ServiceAccountAssertionType is a service account assertion, verified by
//     the AssertionVerifier, and any other token is a user's, verified by the
//     IssuerStore. Either way the token must then pass that verifier in full,
//     so an IdP can't mint a service account and a certificate can't become a
//     user.
//
// A request with a client certificate and a bearer token is rejected, so it's
// never ambiguous which identity applies, as is one with neither. Every
// failure is a codes.Unauthenticated status error with a fixed message per
// kind of failure (e.g. "invalid bearer token"). Why a credential failed is
// logged at V(1) and never returned: the cause can hold whatever an identity
// provider answered, and anyone who can register an issuer chooses that.
func (a *Authenticator) Authenticate(ctx context.Context) (context.Context, error) {
	t, err := a.authenticate(ctx)
	if err != nil {
		public := "unauthenticated"
		if ae, ok := errors.AsType[*authError](err); ok {
			public = ae.public
		}

		a.logger.V(1).Info("rejected credentials", "reason", public, "error", err.Error())
		return nil, status.Error(codes.Unauthenticated, public)
	}

	return withTenant(ctx, t), nil
}

// authenticate identifies the caller. Every error it returns is an
// *authError, so Authenticate never has to fall back to its cause's text.
func (a *Authenticator) authenticate(ctx context.Context) (Tenant, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return Tenant{}, rejected("no peer information on the connection", nil)
	}

	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return Tenant{}, rejected("connection is not using TLS", nil)
	}

	token, hasAuth, err := bearerToken(ctx)
	if err != nil {
		return Tenant{}, err
	}

	switch {
	case len(info.State.VerifiedChains) > 0 && !a.certificates:
		return Tenant{}, rejected("client certificates aren't accepted by this server", nil)
	case len(info.State.VerifiedChains) > 0 && hasAuth:
		return Tenant{}, rejected("request has both a client certificate and an authorization header; use one", nil)
	case len(info.State.VerifiedChains) > 0:
		t, err := tenantFromChains(info.State.VerifiedChains)
		if err != nil {
			return Tenant{}, rejected("invalid client certificate", err)
		}
		return t, nil
	case !hasAuth:
		return Tenant{}, rejected("no client certificate or bearer token", nil)
	}

	typ, err := peekType(token)
	if err != nil {
		return Tenant{}, rejected("malformed bearer token", err)
	}
	if isAssertionType(typ) {
		if a.assertions == nil {
			if a.certificates {
				return Tenant{}, rejected(
					"service account assertions aren't accepted by this server; use a client certificate", nil)
			}
			return Tenant{}, rejected("service account assertions aren't accepted by this server", nil)
		}
		t, err := a.assertions.Verify(token)
		if err != nil {
			return Tenant{}, rejected("invalid service account assertion", err)
		}
		return t, nil
	}
	if a.tokens == nil {
		return Tenant{}, rejected("user bearer tokens aren't accepted by this server", nil)
	}
	t, err := a.tokens.Verify(ctx, token)
	if err != nil {
		return Tenant{}, rejected("invalid bearer token", err)
	}
	return t, nil
}

// Error returns the public message and the cause, for logs.
func (e *authError) Error() string {
	if e.cause == nil {
		return e.public
	}
	return e.public + ": " + e.cause.Error()
}

// Unwrap returns the cause.
func (e *authError) Unwrap() error {
	return e.cause
}

// RequireGlobalAdmin returns nil if the RPC's tenant is a global admin.
// Otherwise it returns a codes.PermissionDenied status error, or
// codes.Unauthenticated if the context has no tenant at all (Authenticate
// didn't run), so it fails closed if it's wired up without Authenticate.
func RequireGlobalAdmin(ctx context.Context) error {
	t, ok := TenantFromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	if !t.Is(RoleGlobalAdmin) {
		return status.Errorf(codes.PermissionDenied, "%s %q is not a global admin", t.Principal.Kind, t.Principal.Name)
	}

	return nil
}

// RequireAccount returns nil if the RPC's tenant belongs to an account, which
// every tenant-scoped RPC needs, so no handler runs with an empty account ID.
// Global admins pass, scoped to PlatformAccountID like any of its users. It
// fails closed the same way as RequireGlobalAdmin.
func RequireAccount(ctx context.Context) error {
	t, ok := TenantFromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	if t.AccountID == "" {
		return status.Errorf(codes.PermissionDenied, "%s %q doesn't belong to an account", t.Principal.Kind, t.Principal.Name)
	}

	return nil
}

// RequireAccountAdmin returns nil if the RPC's tenant is an admin of its
// account. Only users can be account admins, so service accounts are denied
// with codes.PermissionDenied. Global admins are admins of PlatformAccountID,
// so they pass, scoped to that account. It fails closed the same way as
// RequireGlobalAdmin.
func RequireAccountAdmin(ctx context.Context) error {
	t, ok := TenantFromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	if !t.Is(RoleAdmin) || t.AccountID == "" {
		return status.Errorf(codes.PermissionDenied, "%s %q is not an admin of an account", t.Principal.Kind, t.Principal.Name)
	}

	return nil
}

// RequireServiceAccount returns nil if the RPC's caller is a service account
// (authenticated by its client certificate, over mTLS or as an assertion). Users are denied with
// codes.PermissionDenied. It fails closed the same way as RequireGlobalAdmin.
func RequireServiceAccount(ctx context.Context) error {
	t, ok := TenantFromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	if t.Principal.Kind != PrincipalServiceAccount || t.AccountID == "" {
		return status.Errorf(codes.PermissionDenied, "%s %q is not a service account", t.Principal.Kind, t.Principal.Name)
	}

	return nil
}

// rejected returns an *authError that tells the caller public and logs
// cause.
func rejected(public string, cause error) error {
	return &authError{public: public, cause: cause}
}

func withTenant(ctx context.Context, t Tenant) context.Context {
	return context.WithValue(ctx, tenantKey{}, t)
}

// bearerToken returns the token from the request's authorization header, and
// whether the request has one at all. A header that isn't a single
// "Bearer <token>" is an error rather than being ignored.
func bearerToken(ctx context.Context) (string, bool, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get("authorization")
	switch len(values) {
	case 0:
		return "", false, nil
	case 1:
	default:
		return "", true, rejected("request has more than one authorization header", nil)
	}

	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "bearer") || token == "" {
		return "", true, rejected(`unsupported authorization scheme; want "Bearer <token>"`, nil)
	}

	return token, true, nil
}
