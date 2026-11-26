package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

type (
	// IdentityService implements the identity.v1.IdentityService gRPC API,
	// which lets account admins manage their own account's OIDC identity
	// providers.
	//
	// The account always comes from the caller's tenant
	// (identity.TenantFromContext), never from the request, so an admin can
	// only ever reach their own account's providers: another account's
	// provider ID is NotFound, exactly like one that doesn't exist. The
	// Server requires identity.RequireAccountAdmin for every RPC before the
	// handler runs.
	//
	// It embeds UnimplementedIdentityServiceServer (by value, as gRPC
	// requires) so RPCs added to the proto later return codes.Unimplemented
	// until they're implemented here. Requests are validated by the Server's
	// protovalidate interceptor before they reach these methods.
	//
	// An admin can't register, or change a provider's issuer to, an issuer
	// that any other account registers (deleted accounts included), so one
	// account can't attach to another's identity provider. The exception is
	// an issuer in sharedIssuers (Config.SharedIssuers), such as Google,
	// which every account may register with its own audience. Edits that keep
	// the issuer are always allowed, even after a global admin has shared it.
	// Global admins can share any other issuer through IdentityAdminService.
	//
	// Errors are gRPC status errors: InvalidArgument for a provider the
	// issuer store couldn't load, NotFound for an unknown provider or
	// account, FailedPrecondition for a deleted account, another account's
	// issuer, or removing the platform account's last provider that can grant
	// admin (which would leave nobody able to become a global admin),
	// AlreadyExists for an issuer and audience another provider has,
	// and Internal (logged, with the cause kept out of the response)
	// otherwise.
	IdentityService struct {
		identityv1.UnimplementedIdentityServiceServer
		providers

		// sharedIssuers are the issuers this service registers without
		// store.ExclusiveIssuer, matched exactly.
		sharedIssuers []string
	}

	// IdentityAdminService implements the identityadmin.v1.IdentityAdminService
	// gRPC API, which lets global admins manage any account's identity
	// providers. Its RPCs act on the account ID in the request, which is why
	// it's a separate service: the Server's policy authorizes by method, not
	// by request, so it requires a global admin for every RPC here, while
	// IdentityService only needs an account admin because its handlers take
	// the account from the caller.
	//
	// Unlike IdentityService, it may register an issuer that other accounts
	// already register (with a different audience), which is how shared
	// issuers are set up. It embeds UnimplementedIdentityAdminServiceServer
	// by value, and maps errors like IdentityService.
	IdentityAdminService struct {
		identityadmin.UnimplementedIdentityAdminServiceServer
		providers
	}

	// providers does the work for both identity services, on whichever
	// account they pass. Callers are responsible for choosing that account.
	providers struct {
		store  *store.Store
		logger logr.Logger
	}
)

// CreateProvider registers a provider for the caller's account.
func (s *IdentityService) CreateProvider(
	ctx context.Context, req *identityv1.CreateProviderRequest,
) (*identityv1.CreateProviderResponse, error) {
	accountID, err := callerAccountID(ctx)
	if err != nil {
		return nil, err
	}

	p, err := s.create(ctx, accountID, req.GetSpec(), s.issuerOptions(req.GetSpec().GetIssuer())...)
	if err != nil {
		return nil, err
	}

	return identityv1.CreateProviderResponse_builder{Provider: p}.Build(), nil
}

// DeleteProvider removes one of the caller's account's providers.
func (s *IdentityService) DeleteProvider(
	ctx context.Context, req *identityv1.DeleteProviderRequest,
) (*identityv1.DeleteProviderResponse, error) {
	accountID, err := callerAccountID(ctx)
	if err != nil {
		return nil, err
	}

	p, err := s.delete(ctx, accountID, req.GetId())
	if err != nil {
		return nil, err
	}

	return identityv1.DeleteProviderResponse_builder{Provider: p}.Build(), nil
}

// GetProvider returns one of the caller's account's providers.
func (s *IdentityService) GetProvider(
	ctx context.Context, req *identityv1.GetProviderRequest,
) (*identityv1.GetProviderResponse, error) {
	accountID, err := callerAccountID(ctx)
	if err != nil {
		return nil, err
	}

	p, err := s.get(ctx, accountID, req.GetId())
	if err != nil {
		return nil, err
	}

	return identityv1.GetProviderResponse_builder{Provider: p}.Build(), nil
}

// ListProviders returns the caller's account's providers.
func (s *IdentityService) ListProviders(
	ctx context.Context, _ *identityv1.ListProvidersRequest,
) (*identityv1.ListProvidersResponse, error) {
	accountID, err := callerAccountID(ctx)
	if err != nil {
		return nil, err
	}

	ps, err := s.list(ctx, accountID)
	if err != nil {
		return nil, err
	}

	return identityv1.ListProvidersResponse_builder{Providers: ps}.Build(), nil
}

// UpdateProvider replaces the spec of one of the caller's account's
// providers.
func (s *IdentityService) UpdateProvider(
	ctx context.Context, req *identityv1.UpdateProviderRequest,
) (*identityv1.UpdateProviderResponse, error) {
	accountID, err := callerAccountID(ctx)
	if err != nil {
		return nil, err
	}

	p, err := s.update(ctx, accountID, req.GetId(), req.GetSpec(), s.issuerOptions(req.GetSpec().GetIssuer())...)
	if err != nil {
		return nil, err
	}

	return identityv1.UpdateProviderResponse_builder{Provider: p}.Build(), nil
}

// issuerOptions returns the store options for an account admin's write
// naming issuer: store.ExclusiveIssuer, unless issuer is exactly one of the
// shared issuers.
func (s *IdentityService) issuerOptions(issuer string) []store.ProviderOption {
	if slices.Contains(s.sharedIssuers, issuer) {
		return nil
	}

	return []store.ProviderOption{store.ExclusiveIssuer()}
}

// CreateProvider registers a provider for the requested account.
func (s *IdentityAdminService) CreateProvider(
	ctx context.Context, req *identityadmin.CreateProviderRequest,
) (*identityadmin.CreateProviderResponse, error) {
	p, err := s.create(ctx, req.GetAccountId(), req.GetSpec())
	if err != nil {
		return nil, err
	}

	return identityadmin.CreateProviderResponse_builder{Provider: p}.Build(), nil
}

// DeleteProvider removes one of the requested account's providers.
func (s *IdentityAdminService) DeleteProvider(
	ctx context.Context, req *identityadmin.DeleteProviderRequest,
) (*identityadmin.DeleteProviderResponse, error) {
	p, err := s.delete(ctx, req.GetAccountId(), req.GetId())
	if err != nil {
		return nil, err
	}

	return identityadmin.DeleteProviderResponse_builder{Provider: p}.Build(), nil
}

// GetProvider returns one of the requested account's providers.
func (s *IdentityAdminService) GetProvider(
	ctx context.Context, req *identityadmin.GetProviderRequest,
) (*identityadmin.GetProviderResponse, error) {
	p, err := s.get(ctx, req.GetAccountId(), req.GetId())
	if err != nil {
		return nil, err
	}

	return identityadmin.GetProviderResponse_builder{Provider: p}.Build(), nil
}

// ListProviders returns the requested account's providers.
func (s *IdentityAdminService) ListProviders(
	ctx context.Context, req *identityadmin.ListProvidersRequest,
) (*identityadmin.ListProvidersResponse, error) {
	ps, err := s.list(ctx, req.GetAccountId())
	if err != nil {
		return nil, err
	}

	return identityadmin.ListProvidersResponse_builder{Providers: ps}.Build(), nil
}

// UpdateProvider replaces the spec of one of the requested account's
// providers.
func (s *IdentityAdminService) UpdateProvider(
	ctx context.Context, req *identityadmin.UpdateProviderRequest,
) (*identityadmin.UpdateProviderResponse, error) {
	p, err := s.update(ctx, req.GetAccountId(), req.GetId(), req.GetSpec())
	if err != nil {
		return nil, err
	}

	return identityadmin.UpdateProviderResponse_builder{Provider: p}.Build(), nil
}

func (p providers) create(
	ctx context.Context, accountID string, spec *identityv1.ProviderSpec, opts ...store.ProviderOption,
) (*identityv1.Provider, error) {
	const what = "creating identity provider"

	s, err := specFromProto(spec)
	if err != nil {
		return nil, p.error(err, what, accountID, 0)
	}

	created, err := p.store.CreateIdentityProvider(ctx, accountID, s, opts...)
	if err != nil {
		return nil, p.error(err, what, accountID, 0)
	}

	return p.proto(created, what)
}

func (p providers) delete(ctx context.Context, accountID string, id int64) (*identityv1.Provider, error) {
	const what = "deleting identity provider"

	deleted, err := p.store.DeleteIdentityProvider(ctx, accountID, id)
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	return p.proto(deleted, what)
}

func (p providers) get(ctx context.Context, accountID string, id int64) (*identityv1.Provider, error) {
	const what = "getting identity provider"

	got, err := p.store.GetIdentityProvider(ctx, accountID, id)
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	return p.proto(got, what)
}

func (p providers) list(ctx context.Context, accountID string) ([]*identityv1.Provider, error) {
	const what = "listing identity providers"

	listed, err := p.store.ListIdentityProviders(ctx, accountID)
	if err != nil {
		return nil, p.error(err, what, accountID, 0)
	}

	out := make([]*identityv1.Provider, 0, len(listed))
	for _, l := range listed {
		pb, err := p.proto(l, what)
		if err != nil {
			return nil, err
		}

		out = append(out, pb)
	}

	return out, nil
}

func (p providers) update(
	ctx context.Context, accountID string, id int64, spec *identityv1.ProviderSpec, opts ...store.ProviderOption,
) (*identityv1.Provider, error) {
	const what = "updating identity provider"

	s, err := specFromProto(spec)
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	updated, err := p.store.UpdateIdentityProvider(ctx, accountID, id, s, opts...)
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	return p.proto(updated, what)
}

// error converts an error from doing what to accountID's provider id (0 when
// there's none yet) into a status error, logging anything unexpected.
// An invalid provider is the caller's own input, so its cause is returned;
// any other cause stays in the logs.
func (p providers) error(err error, what, accountID string, id int64) error {
	switch {
	case errors.Is(err, store.ErrInvalidProvider):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, store.ErrNotFound) && id == 0:
		return status.Errorf(codes.NotFound, "account %q not found", accountID)
	case errors.Is(err, store.ErrNotFound):
		return status.Errorf(codes.NotFound, "identity provider %d not found", id)
	case errors.Is(err, store.ErrAccountDeleted):
		return status.Errorf(codes.FailedPrecondition, "account %q is deleted; undelete it first", accountID)
	case errors.Is(err, store.ErrProviderTaken):
		return status.Error(codes.AlreadyExists, "an identity provider with this issuer and audience already exists")
	case errors.Is(err, store.ErrLastPlatformAdmin):
		return status.Error(codes.FailedPrecondition,
			"the platform account must keep an identity provider with an admin role claim; add another one first")
	case errors.Is(err, store.ErrIssuerInUse):
		return status.Error(codes.FailedPrecondition,
			"this issuer is used by another account; a global admin must share it, "+
				"or the operator must list it in oidc.sharedIssuers")
	default:
		p.logger.Error(err, what, "account", accountID, "provider", id)
		return status.Error(codes.Internal, what+" failed")
	}
}

// proto converts a stored provider to its API form. A role the API can't
// express means a bad row, so it's an Internal error.
func (p providers) proto(sp *store.IdentityProvider, what string) (*identityv1.Provider, error) {
	claims := make([]*identityv1.RoleClaim, 0, len(sp.RoleClaims))
	for _, c := range sp.RoleClaims {
		role, err := roleToProto(c.Role)
		if err != nil {
			return nil, p.error(fmt.Errorf("reading identity provider %d: %w", sp.ID, err), what, sp.AccountID, sp.ID)
		}

		claims = append(claims, identityv1.RoleClaim_builder{Name: new(c.Name), Value: new(c.Value), Role: role.Enum()}.Build())
	}

	return identityv1.Provider_builder{
		Id:        new(sp.ID),
		AccountId: new(sp.AccountID),
		Spec: identityv1.ProviderSpec_builder{
			Issuer:           new(sp.Issuer),
			Audience:         new(sp.Audience),
			RequireRoleClaim: new(sp.RequireRoleClaim),
			RoleClaims:       claims,
		}.Build(),
		CreatedAt: timestamppb.New(sp.CreatedAt),
		UpdatedAt: timestamppb.New(sp.UpdatedAt),
	}.Build(), nil
}

// callerAccountID returns the account of the authenticated caller. It fails
// closed: a missing tenant is Unauthenticated and a tenant without an
// account is PermissionDenied, so a handler never acts on an empty account.
func callerAccountID(ctx context.Context) (string, error) {
	t, ok := identity.TenantFromContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	if t.AccountID == "" {
		return "", status.Errorf(codes.PermissionDenied, "%s %q doesn't belong to an account",
			t.Principal.Kind, t.Principal.Name)
	}

	return t.AccountID, nil
}

// specFromProto converts an API spec to the store's form. Validation rejects
// unknown roles, so one here is a bug and fails rather than guessing.
func specFromProto(spec *identityv1.ProviderSpec) (store.IdentityProviderSpec, error) {
	claims := make([]identity.RoleClaim, 0, len(spec.GetRoleClaims()))
	for _, c := range spec.GetRoleClaims() {
		role, err := roleFromProto(c.GetRole())
		if err != nil {
			return store.IdentityProviderSpec{}, err
		}

		claims = append(claims, identity.RoleClaim{Name: c.GetName(), Value: c.GetValue(), Role: role})
	}

	return store.IdentityProviderSpec{
		Issuer:           spec.GetIssuer(),
		Audience:         spec.GetAudience(),
		RequireRoleClaim: spec.GetRequireRoleClaim(),
		RoleClaims:       claims,
	}, nil
}

// roleFromProto maps an API role to the one role bit it grants.
func roleFromProto(r identityv1.Role) (identity.Role, error) {
	switch r {
	case identityv1.Role_ROLE_MEMBER:
		return identity.RoleMember, nil
	case identityv1.Role_ROLE_ADMIN:
		return identity.RoleAdmin, nil
	default:
		return 0, fmt.Errorf("role claim has unsupported role %v", r)
	}
}

// roleToProto is the inverse of roleFromProto.
func roleToProto(r identity.Role) (identityv1.Role, error) {
	switch r {
	case identity.RoleMember:
		return identityv1.Role_ROLE_MEMBER, nil
	case identity.RoleAdmin:
		return identityv1.Role_ROLE_ADMIN, nil
	default:
		return identityv1.Role_ROLE_UNSPECIFIED, fmt.Errorf("role claim has unsupported role %v", r)
	}
}
