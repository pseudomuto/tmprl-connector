package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// dexCallTimeout is the default bound on one RPC's work in Dex, and so
	// on how long it holds the account's row lock (Config.DexCallTimeout).
	dexCallTimeout = 10 * time.Second

	// reloadTimeout bounds the reload after a write, which runs detached
	// from the caller's context.
	reloadTimeout = 10 * time.Second
)

// errLastPlatformAdmin means a write would leave the platform account with
// no provider whose role claims can grant admin, so nobody could become a
// global admin.
var errLastPlatformAdmin = errors.New("the platform account must keep an identity provider with an admin role claim")

type (
	// IdentityService implements the identity.v1.IdentityService gRPC API,
	// which lets account admins manage their own account's identity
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
	// Errors are gRPC status errors: InvalidArgument for a spec Dex mustn't
	// be given (including an issuer that doesn't resolve only to public
	// addresses, or a create without a client secret), NotFound for an
	// unknown provider or account, FailedPrecondition for a write to a
	// deleted account or one removing the platform account's last provider
	// that can grant admin (which would leave nobody able to become a global
	// admin), Unavailable when Dex doesn't answer in time (see
	// Config.DexCallTimeout), and Internal (logged, with the cause kept out
	// of the response) otherwise.
	IdentityService struct {
		identityv1.UnimplementedIdentityServiceServer
		providers
	}

	// IdentityAdminService implements the identityadmin.v1.IdentityAdminService
	// gRPC API, which lets global admins manage any account's identity
	// providers. Its RPCs act on the account ID in the request, which is why
	// it's a separate service: the Server's policy authorizes by method, not
	// by request, so it requires a global admin for every RPC here, while
	// IdentityService only needs an account admin because its handlers take
	// the account from the caller.
	//
	// It embeds UnimplementedIdentityAdminServiceServer by value, and maps
	// errors like IdentityService.
	IdentityAdminService struct {
		identityadmin.UnimplementedIdentityAdminServiceServer
		providers
	}

	// providers does the work for both identity services, on whichever
	// account they pass. Callers are responsible for choosing that account;
	// a provider ID never chooses it, since dex scopes every lookup to the
	// account it's given.
	//
	// Providers live in Dex as connectors. Every write holds the account's
	// row lock (store.WithAccount) around its Dex calls, because dex.Client
	// needs writes for one account serialized. Writes require an active
	// account; reads also work on a deleted one. Each RPC's lock and Dex
	// calls share one deadline (timeout), so a Dex that stops answering
	// fails the RPC instead of holding the lock until the caller gives up.
	providers struct {
		dex     *dex.Client
		store   *store.Store
		timeout time.Duration

		// reload is called after every successful write, so this replica
		// authenticates with the new providers right away. Its error is
		// logged, not returned: the write already happened.
		reload func(context.Context) error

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

	p, err := s.create(ctx, accountID, req.GetSpec())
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

	p, err := s.update(ctx, accountID, req.GetId(), req.GetSpec())
	if err != nil {
		return nil, err
	}

	return identityv1.UpdateProviderResponse_builder{Provider: p}.Build(), nil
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
	ctx context.Context, accountID string, spec *identityv1.ProviderSpec,
) (*identityv1.Provider, error) {
	const what = "creating identity provider"

	dexCtx, cancel := p.dexContext(ctx)
	defer cancel()

	s, err := specFromProto(spec)
	if err != nil {
		return nil, p.error(err, what, accountID, "")
	}

	var created dex.Connector
	err = p.store.WithAccount(dexCtx, accountID, true, func(ctx context.Context) error {
		var err error
		created, err = p.dex.CreateConnector(ctx, accountID, s)
		return err
	})
	if err != nil {
		return nil, p.error(err, what, accountID, "")
	}

	p.reloadAfter(ctx, what, accountID, created.ID)
	return p.proto(created, what)
}

func (p providers) delete(ctx context.Context, accountID, id string) (*identityv1.Provider, error) {
	const what = "deleting identity provider"

	dexCtx, cancel := p.dexContext(ctx)
	defer cancel()

	var deleted dex.Connector
	err := p.store.WithAccount(dexCtx, accountID, true, func(ctx context.Context) error {
		var err error
		if deleted, err = p.dex.GetConnector(ctx, accountID, id); err != nil {
			return err
		}
		if err := p.checkPlatformAdmin(ctx, accountID, id, nil); err != nil {
			return err
		}

		return p.dex.DeleteConnector(ctx, accountID, id)
	})
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	p.reloadAfter(ctx, what, accountID, id)
	return p.proto(deleted, what)
}

func (p providers) get(ctx context.Context, accountID, id string) (*identityv1.Provider, error) {
	const what = "getting identity provider"

	dexCtx, cancel := p.dexContext(ctx)
	defer cancel()

	var got dex.Connector
	err := p.store.WithAccount(dexCtx, accountID, false, func(ctx context.Context) error {
		var err error
		got, err = p.dex.GetConnector(ctx, accountID, id)
		return err
	})
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	return p.proto(got, what)
}

func (p providers) list(ctx context.Context, accountID string) ([]*identityv1.Provider, error) {
	const what = "listing identity providers"

	dexCtx, cancel := p.dexContext(ctx)
	defer cancel()

	var listed []dex.Connector
	err := p.store.WithAccount(dexCtx, accountID, false, func(ctx context.Context) error {
		var err error
		listed, err = p.dex.ListConnectors(ctx, accountID)
		return err
	})
	if err != nil {
		return nil, p.error(err, what, accountID, "")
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
	ctx context.Context, accountID, id string, spec *identityv1.ProviderSpec,
) (*identityv1.Provider, error) {
	const what = "updating identity provider"

	dexCtx, cancel := p.dexContext(ctx)
	defer cancel()

	s, err := specFromProto(spec)
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	var updated dex.Connector
	err = p.store.WithAccount(dexCtx, accountID, true, func(ctx context.Context) error {
		if err := p.checkPlatformAdmin(ctx, accountID, id, &s); err != nil {
			return err
		}

		var err error
		updated, err = p.dex.UpdateConnector(ctx, accountID, id, s)
		return err
	})
	if err != nil {
		return nil, p.error(err, what, accountID, id)
	}

	p.reloadAfter(ctx, what, accountID, id)
	return p.proto(updated, what)
}

// checkPlatformAdmin returns errLastPlatformAdmin if, once connector id's
// spec is replaced with next (or the connector is removed, when next is
// nil), none of the platform account's connectors would have a role claim
// granting identity.RoleAdmin. It reads Dex's current state, so the caller
// must hold the platform account's lock. Other accounts, and an id the
// platform doesn't have (which the write itself reports as NotFound), pass.
func (p providers) checkPlatformAdmin(ctx context.Context, accountID, id string, next *dex.ConnectorSpec) error {
	if accountID != identity.PlatformAccountID {
		return nil
	}

	conns, err := p.dex.ListConnectors(ctx, accountID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(conns, func(c dex.Connector) bool { return c.ID == id }) {
		return nil
	}

	for _, c := range conns {
		spec := c.Spec
		if c.ID == id {
			if next == nil {
				continue
			}
			spec = *next
		}

		if slices.ContainsFunc(spec.RoleClaims, func(rc identity.RoleClaim) bool { return rc.Role == identity.RoleAdmin }) {
			return nil
		}
	}

	return errLastPlatformAdmin
}

// dexContext bounds ctx by p.timeout, or dexCallTimeout when that's zero,
// for an RPC's lock and Dex calls.
func (p providers) dexContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := p.timeout
	if timeout == 0 {
		timeout = dexCallTimeout
	}

	return context.WithTimeout(ctx, timeout)
}

// error converts an error from doing what to accountID's provider id (empty
// when there's none yet) into a status error, logging anything unexpected.
// A rejected spec is the caller's own input, so its cause is returned. An
// issuer the host check refused, or one on the broker's own host, gets a
// fixed message and the cause is only logged: it names the addresses
// the host resolved to, the resolver's error, or the broker's in-cluster
// host, and any of them would let a caller probe internal DNS. Any other cause
// stays in the logs. So does a deadline expiring, which means Dex (or the
// account's lock) didn't answer in time: it's Unavailable, since a retry
// may well succeed.
func (p providers) error(err error, what, accountID, id string) error {
	switch {
	case errors.Is(err, dex.ErrBrokerIssuer):
		p.logger.Info("refused an issuer on the broker's own host",
			"op", what, "account", accountID, "provider", id, "err", err.Error())
		return status.Error(codes.InvalidArgument, "issuer can't be this service's own identity broker")
	case errors.Is(err, dex.ErrForbiddenIssuer):
		p.logger.Info("refused an internal issuer",
			"op", what, "account", accountID, "provider", id, "err", err.Error())
		return status.Error(codes.InvalidArgument, "issuer must resolve only to public addresses")
	case errors.Is(err, dex.ErrIssuerLookup):
		p.logger.Info("refused an issuer whose host couldn't be resolved",
			"op", what, "account", accountID, "provider", id, "err", err.Error())
		return status.Error(codes.InvalidArgument, "issuer host could not be resolved")
	case errors.Is(err, dex.ErrInvalidSpec):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, dex.ErrNotFound):
		return status.Errorf(codes.NotFound, "identity provider %q not found", id)
	case errors.Is(err, store.ErrNotFound):
		return status.Errorf(codes.NotFound, "account %q not found", accountID)
	case errors.Is(err, store.ErrAccountDeleted):
		return status.Errorf(codes.FailedPrecondition, "account %q is deleted; undelete it first", accountID)
	case errors.Is(err, errLastPlatformAdmin):
		return status.Error(codes.FailedPrecondition, errLastPlatformAdmin.Error()+"; add another one first")
	case errors.Is(err, context.DeadlineExceeded), status.Code(err) == codes.DeadlineExceeded:
		p.logger.Error(err, what+" timed out", "account", accountID, "provider", id)
		return status.Error(codes.Unavailable, what+" timed out")
	default:
		p.logger.Error(err, what, "account", accountID, "provider", id)
		return status.Error(codes.Internal, what+" failed")
	}
}

// proto converts a connector read from Dex to its API form. The connector
// carries no client secret, so neither does the result. A role the API
// can't express means a bad connector, so it's an Internal error.
func (p providers) proto(c dex.Connector, what string) (*identityv1.Provider, error) {
	claims := make([]*identityv1.RoleClaim, 0, len(c.Spec.RoleClaims))
	for _, rc := range c.Spec.RoleClaims {
		role, err := roleToProto(rc.Role)
		if err != nil {
			return nil, p.error(fmt.Errorf("reading identity provider %s: %w", c.ID, err), what, c.AccountID, c.ID)
		}

		claims = append(claims, identityv1.RoleClaim_builder{Name: new(rc.Name), Value: new(rc.Value), Role: role.Enum()}.Build())
	}

	groups := make([]*identityv1.OIDCConnector_GroupFromClaims, 0, len(c.Spec.OIDC.GroupsFromClaims))
	for _, g := range c.Spec.OIDC.GroupsFromClaims {
		groups = append(groups, identityv1.OIDCConnector_GroupFromClaims_builder{
			Claims:         slices.Clone(g.Claims),
			Delimiter:      new(g.Delimiter),
			ClearDelimiter: new(g.ClearDelimiter),
			Prefix:         new(g.Prefix),
		}.Build())
	}

	return identityv1.Provider_builder{
		Id:        new(c.ID),
		AccountId: new(c.AccountID),
		Spec: identityv1.ProviderSpec_builder{
			Name: new(c.Spec.Name),
			Oidc: identityv1.OIDCConnector_builder{
				Issuer:               new(c.Spec.OIDC.Issuer),
				ClientId:             new(c.Spec.OIDC.ClientID),
				Scopes:               slices.Clone(c.Spec.OIDC.Scopes),
				InsecureEnableGroups: new(c.Spec.OIDC.InsecureEnableGroups),
				GroupsFromClaims:     groups,
			}.Build(),
			RequireRoleClaim: new(c.Spec.RequireRoleClaim),
			RoleClaims:       claims,
		}.Build(),
	}.Build(), nil
}

// reloadAfter reloads the providers this replica authenticates with after
// a successful write. A failure is only logged: the write happened, and the
// periodic reload catches up. It ignores ctx's cancellation, so a caller
// hanging up right after the write doesn't skip the reload, but has its own
// deadline, so a source that stops answering can't hang the RPC.
func (p providers) reloadAfter(ctx context.Context, what, accountID, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reloadTimeout)
	defer cancel()

	if err := p.reload(ctx); err != nil {
		p.logger.Error(err, "reloading identity providers after "+what, "account", accountID, "provider", id)
	}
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

// specFromProto converts an API spec to Dex's form. Validation rejects a
// spec without a connector and unknown roles, so either here is a bug: a
// missing connector is refused as an invalid spec, and an unknown role fails
// rather than being guessed at.
func specFromProto(spec *identityv1.ProviderSpec) (dex.ConnectorSpec, error) {
	if spec.WhichConnector() != identityv1.ProviderSpec_Oidc_case {
		return dex.ConnectorSpec{}, fmt.Errorf("%w: a provider needs an OIDC connector", dex.ErrInvalidSpec)
	}

	claims := make([]identity.RoleClaim, 0, len(spec.GetRoleClaims()))
	for _, c := range spec.GetRoleClaims() {
		role, err := roleFromProto(c.GetRole())
		if err != nil {
			return dex.ConnectorSpec{}, err
		}

		claims = append(claims, identity.RoleClaim{Name: c.GetName(), Value: c.GetValue(), Role: role})
	}

	oidc := spec.GetOidc()
	groups := make([]dex.GroupFromClaims, 0, len(oidc.GetGroupsFromClaims()))
	for _, g := range oidc.GetGroupsFromClaims() {
		groups = append(groups, dex.GroupFromClaims{
			Claims:         slices.Clone(g.GetClaims()),
			Delimiter:      g.GetDelimiter(),
			ClearDelimiter: g.GetClearDelimiter(),
			Prefix:         g.GetPrefix(),
		})
	}

	return dex.ConnectorSpec{
		Name: spec.GetName(),
		OIDC: dex.OIDCConnector{
			Issuer:               oidc.GetIssuer(),
			ClientID:             oidc.GetClientId(),
			ClientSecret:         oidc.GetClientSecret(),
			Scopes:               slices.Clone(oidc.GetScopes()),
			InsecureEnableGroups: oidc.GetInsecureEnableGroups(),
			GroupsFromClaims:     groups,
		},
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
