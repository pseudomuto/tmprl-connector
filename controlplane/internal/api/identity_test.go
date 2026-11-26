package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// acmeAccountID is the account servertest.Issuers' acme tokens belong to.
// config creates it in the store.
const acmeAccountID = "acmeco"

// Validation rules are tested next to the protos, and the store's semantics
// in store. These tests cover the handlers: that each service acts on the
// right account and maps the store's errors to the right codes.

func TestIdentityServiceManagesOwnProviders(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	client := identityv1.NewIdentityServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, issuers.AccountAdmin(t))

	spec := providerSpec("https://idp.acme.example.com")
	created, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: spec}.Build())
	require.NoError(t, err)
	p := created.GetProvider()
	require.NotEmpty(t, p.GetId())
	require.Equal(t, acmeAccountID, p.GetAccountId())
	requireSpec(t, spec, p.GetSpec())
	require.NotNil(t, p.GetCreatedAt())
	require.NotNil(t, p.GetUpdatedAt())

	got, err := client.GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: new(p.GetId())}.Build())
	require.NoError(t, err)
	require.Equal(t, acmeAccountID, got.GetProvider().GetAccountId())
	requireSpec(t, spec, got.GetProvider().GetSpec())

	listed, err := client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
	require.NoError(t, err)
	require.Len(t, listed.GetProviders(), 1)
	require.Equal(t, p.GetId(), listed.GetProviders()[0].GetId())
	require.Equal(t, acmeAccountID, listed.GetProviders()[0].GetAccountId())

	changed := identityv1.ProviderSpec_builder{
		Issuer:   new("https://new.acme.example.com"),
		Audience: new("new-aud"),
		RoleClaims: []*identityv1.RoleClaim{
			identityv1.RoleClaim_builder{Name: new("roles"), Value: new("root"), Role: identityv1.Role_ROLE_ADMIN.Enum()}.Build(),
		},
	}.Build()
	updated, err := client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{Id: new(p.GetId()), Spec: changed}.Build())
	require.NoError(t, err)
	require.Equal(t, p.GetId(), updated.GetProvider().GetId())
	require.Equal(t, acmeAccountID, updated.GetProvider().GetAccountId())

	// The server reports every stored field, so require_role_claim, which the
	// request left unset, comes back explicitly false.
	want := proto.CloneOf(changed)
	want.SetRequireRoleClaim(false)
	requireSpec(t, want, updated.GetProvider().GetSpec())

	deleted, err := client.DeleteProvider(ctx, identityv1.DeleteProviderRequest_builder{Id: new(p.GetId())}.Build())
	require.NoError(t, err)
	require.Equal(t, acmeAccountID, deleted.GetProvider().GetAccountId())
	requireSpec(t, want, deleted.GetProvider().GetSpec())

	_, err = client.GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: new(p.GetId())}.Build())
	require.Equal(t, codes.NotFound, status.Code(err), "getting a deleted provider: %v", err)
}

func TestIdentityServiceIsScopedToTheCallersAccount(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	adminCtx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	other := createAccount(t, conn, adminCtx, "Globex")
	theirs, err := identityadmin.NewIdentityAdminServiceClient(conn).CreateProvider(adminCtx,
		identityadmin.CreateProviderRequest_builder{AccountId: new(other), Spec: providerSpec("https://idp.globex.example.com")}.Build())
	require.NoError(t, err)
	id := theirs.GetProvider().GetId()

	client := identityv1.NewIdentityServiceClient(conn)
	ctx := servertest.TokenContext(t, issuers.AccountAdmin(t))

	tests := []struct {
		name string
		call func() (proto.Message, error)
	}{
		{
			name: "get",
			call: func() (proto.Message, error) {
				return client.GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: new(id)}.Build())
			},
		},
		{
			name: "update",
			call: func() (proto.Message, error) {
				return client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{
					Id: new(id), Spec: providerSpec("https://hijacked.example.com"),
				}.Build())
			},
		},
		{
			name: "delete",
			call: func() (proto.Message, error) {
				return client.DeleteProvider(ctx, identityv1.DeleteProviderRequest_builder{Id: new(id)}.Build())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name+" of another account's provider isn't found", func(t *testing.T) {
			resp, err := tt.call()
			require.Equal(t, codes.NotFound, status.Code(err), "err: %v", err)
			require.Nil(t, resp, "no data from another account")
		})
	}

	t.Run("list leaves out another account's provider", func(t *testing.T) {
		listed, err := client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
		require.NoError(t, err)
		require.Empty(t, listed.GetProviders())
	})

	t.Run("the other account's provider is unchanged", func(t *testing.T) {
		got, err := identityadmin.NewIdentityAdminServiceClient(conn).GetProvider(adminCtx,
			identityadmin.GetProviderRequest_builder{AccountId: new(other), Id: new(id)}.Build())
		require.NoError(t, err)
		require.True(t, proto.Equal(theirs.GetProvider(), got.GetProvider()), "got %v", got.GetProvider())
	})
}

func TestIdentityAdminServiceManagesAnyAccount(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityadmin.NewIdentityAdminServiceClient(conn)
	ctx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	acct := createAccount(t, conn, ctx, "Initech")
	spec := providerSpec("https://idp.initech.example.com")
	created, err := client.CreateProvider(ctx, identityadmin.CreateProviderRequest_builder{AccountId: new(acct), Spec: spec}.Build())
	require.NoError(t, err)
	require.Equal(t, acct, created.GetProvider().GetAccountId())
	requireSpec(t, spec, created.GetProvider().GetSpec())

	listed, err := client.ListProviders(ctx, identityadmin.ListProvidersRequest_builder{AccountId: new(acct)}.Build())
	require.NoError(t, err)
	require.Len(t, listed.GetProviders(), 1)
	require.True(t, proto.Equal(created.GetProvider(), listed.GetProviders()[0]), "got %v", listed.GetProviders()[0])

	changed := providerSpec("https://new.initech.example.com")
	updated, err := client.UpdateProvider(ctx, identityadmin.UpdateProviderRequest_builder{
		AccountId: new(acct), Id: new(created.GetProvider().GetId()), Spec: changed,
	}.Build())
	require.NoError(t, err)
	requireSpec(t, changed, updated.GetProvider().GetSpec())

	_, err = client.DeleteProvider(ctx, identityadmin.DeleteProviderRequest_builder{
		AccountId: new(acct), Id: new(created.GetProvider().GetId()),
	}.Build())
	require.NoError(t, err)

	listed, err = client.ListProviders(ctx, identityadmin.ListProvidersRequest_builder{AccountId: new(acct)}.Build())
	require.NoError(t, err)
	require.Empty(t, listed.GetProviders())
}

func TestOnlyGlobalAdminsShareAnIssuerAcrossAccounts(t *testing.T) {
	t.Parallel()

	const shared = "https://shared.example.com"
	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityv1.NewIdentityServiceClient(conn)
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	ctx := servertest.TokenContext(t, issuers.AccountAdmin(t))
	adminCtx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	globex := createAccount(t, conn, adminCtx, "Globex")
	_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
		AccountId: new(globex), Spec: providerSpec(shared),
	}.Build())
	require.NoError(t, err)
	own, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: providerSpec("https://own.example.com")}.Build())
	require.NoError(t, err)

	withAudience := func(issuer, audience string) *identityv1.ProviderSpec {
		spec := providerSpec(issuer)
		spec.SetAudience(audience)
		return spec
	}

	tests := []struct {
		name string
		call func() error
		want codes.Code
	}{
		{
			name: "an account admin can't register another account's issuer",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: withAudience(shared, "acme")}.Build())
				return err
			},
			want: codes.FailedPrecondition,
		},
		{
			name: "an account admin can't move a provider to another account's issuer",
			call: func() error {
				_, err := client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{
					Id: new(own.GetProvider().GetId()), Spec: withAudience(shared, "acme"),
				}.Build())
				return err
			},
			want: codes.FailedPrecondition,
		},
		{
			name: "a global admin can share it through the admin service",
			call: func() error {
				_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
					AccountId: new(acmeAccountID), Spec: withAudience(shared, "acme-shared"),
				}.Build())
				return err
			},
			want: codes.OK,
		},
		{
			name: "a global admin can share an account's own issuer with another account",
			call: func() error {
				_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
					AccountId: new(globex), Spec: withAudience("https://own.example.com", "globex"),
				}.Build())
				return err
			},
			want: codes.OK,
		},
		{
			name: "the owning account's admin can still edit its provider's claims on that issuer",
			call: func() error {
				spec := providerSpec("https://own.example.com")
				spec.SetRoleClaims([]*identityv1.RoleClaim{identityv1.RoleClaim_builder{Name: new("groups"), Value: new("admins"), Role: identityv1.Role_ROLE_ADMIN.Enum()}.Build()})
				_, err := client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{Id: new(own.GetProvider().GetId()), Spec: spec}.Build())
				return err
			},
			want: codes.OK,
		},
		{
			name: "moving that provider to another account's issuer is still refused",
			call: func() error {
				_, err := client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{
					Id: new(own.GetProvider().GetId()), Spec: withAudience(shared, "acme-moved"),
				}.Build())
				return err
			},
			want: codes.FailedPrecondition,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()

			require.Equal(t, tt.want, status.Code(err), "err: %v", err)
			if tt.want == codes.FailedPrecondition {
				require.Contains(t, status.Convert(err).Message(), "global admin")
			}
		})
	}
}

func TestAccountAdminsShareConfiguredSharedIssuers(t *testing.T) {
	t.Parallel()

	const (
		shared    = "https://shared.example.com"
		exclusive = "https://exclusive.example.com"
	)
	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	cfg := config(t, env, issuers)
	cfg.SharedIssuers = []string{shared}
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityv1.NewIdentityServiceClient(conn)
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	ctx := servertest.TokenContext(t, issuers.AccountAdmin(t))
	adminCtx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	withAudience := func(issuer, audience string) *identityv1.ProviderSpec {
		spec := providerSpec(issuer)
		spec.SetAudience(audience)
		return spec
	}

	globex := createAccount(t, conn, adminCtx, "Globex")
	for _, issuer := range []string{shared, exclusive} {
		_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
			AccountId: new(globex), Spec: withAudience(issuer, "globex"),
		}.Build())
		require.NoError(t, err)
	}
	own, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: providerSpec("https://own.example.com")}.Build())
	require.NoError(t, err)

	tests := []struct {
		name string
		call func() error
		want codes.Code
	}{
		{
			name: "an account admin can register a shared issuer another account uses",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: withAudience(shared, "acme")}.Build())
				return err
			},
			want: codes.OK,
		},
		{
			name: "an account admin can move a provider to a shared issuer another account uses",
			call: func() error {
				_, err := client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{
					Id: new(own.GetProvider().GetId()), Spec: withAudience(shared, "acme-moved"),
				}.Build())
				return err
			},
			want: codes.OK,
		},
		{
			name: "an issuer that isn't shared stays exclusive",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: withAudience(exclusive, "acme")}.Build())
				return err
			},
			want: codes.FailedPrecondition,
		},
		{
			name: "a shared issuer's audience another account holds is taken",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: withAudience(shared, "globex")}.Build())
				return err
			},
			want: codes.AlreadyExists,
		},
		{
			name: "a provider on a shared issuer can't move to an issuer that isn't shared",
			call: func() error {
				_, err := client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{
					Id: new(own.GetProvider().GetId()), Spec: withAudience(exclusive, "acme-moved"),
				}.Build())
				return err
			},
			want: codes.FailedPrecondition,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()

			require.Equal(t, tt.want, status.Code(err), "err: %v", err)
			if tt.want == codes.FailedPrecondition {
				require.Contains(t, status.Convert(err).Message(), "oidc.sharedIssuers")
			}
		})
	}
}

func TestIdentityServicesKeepThePlatformsLastAdminProvider(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityv1.NewIdentityServiceClient(conn)
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	adminCtx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	listed, err := admin.ListProviders(adminCtx, identityadmin.ListProvidersRequest_builder{AccountId: proto.String(identity.PlatformAccountID)}.Build())
	require.NoError(t, err)
	require.Len(t, listed.GetProviders(), 1)
	last := listed.GetProviders()[0]
	memberOnly := proto.CloneOf(last.GetSpec())
	memberOnly.SetRoleClaims([]*identityv1.RoleClaim{identityv1.RoleClaim_builder{Name: new("groups"), Value: new("ops"), Role: identityv1.Role_ROLE_MEMBER.Enum()}.Build()})

	tests := []struct {
		name string
		call func() error
	}{
		{
			name: "the admin service can't delete it",
			call: func() error {
				_, err := admin.DeleteProvider(adminCtx, identityadmin.DeleteProviderRequest_builder{
					AccountId: proto.String(identity.PlatformAccountID), Id: new(last.GetId()),
				}.Build())
				return err
			},
		},
		{
			name: "the admin service can't strip its admin claim",
			call: func() error {
				_, err := admin.UpdateProvider(adminCtx, identityadmin.UpdateProviderRequest_builder{
					AccountId: proto.String(identity.PlatformAccountID), Id: new(last.GetId()), Spec: memberOnly,
				}.Build())
				return err
			},
		},
		{
			name: "a global admin can't delete it as the platform's account admin",
			call: func() error {
				_, err := client.DeleteProvider(adminCtx, identityv1.DeleteProviderRequest_builder{Id: new(last.GetId())}.Build())
				return err
			},
		},
		{
			name: "a global admin can't strip its admin claim as the platform's account admin",
			call: func() error {
				_, err := client.UpdateProvider(adminCtx, identityv1.UpdateProviderRequest_builder{Id: new(last.GetId()), Spec: memberOnly}.Build())
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()

			require.Equal(t, codes.FailedPrecondition, status.Code(err), "err: %v", err)
			require.Contains(t, status.Convert(err).Message(), "admin")
		})
	}
}

func TestIdentityServicesMapStoreErrors(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityv1.NewIdentityServiceClient(conn)
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	ctx := servertest.TokenContext(t, issuers.AccountAdmin(t))
	adminCtx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: providerSpec("https://taken.example.com")}.Build())
	require.NoError(t, err)

	gone := createAccount(t, conn, adminCtx, "Gone")
	_, err = accounts.NewAccountsServiceClient(conn).Delete(adminCtx, accounts.DeleteRequest_builder{Id: new(gone)}.Build())
	require.NoError(t, err)

	tests := []struct {
		name    string
		call    func() error
		want    codes.Code
		wantMsg string
	}{
		{
			name: "a duplicate issuer and audience already exists",
			call: func() error {
				_, err := client.CreateProvider(ctx,
					identityv1.CreateProviderRequest_builder{Spec: providerSpec("https://taken.example.com")}.Build())
				return err
			},
			want: codes.AlreadyExists,
		},
		{
			name: "an unknown account isn't found",
			call: func() error {
				_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
					AccountId: new("nosuchacct"), Spec: providerSpec("https://unknown.example.com"),
				}.Build())
				return err
			},
			want: codes.NotFound,
		},
		{
			name: "a deleted account fails its precondition",
			call: func() error {
				_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
					AccountId: new(gone), Spec: providerSpec("https://gone.example.com"),
				}.Build())
				return err
			},
			want: codes.FailedPrecondition,
		},
		{
			// It passes the proto's issuer rule, but the issuer store can't
			// load it, so the store refuses it.
			name: "an issuer the issuer store can't load is invalid",
			call: func() error {
				_, err := client.CreateProvider(ctx,
					identityv1.CreateProviderRequest_builder{Spec: providerSpec("https://%41")}.Build())
				return err
			},
			want:    codes.InvalidArgument,
			wantMsg: store.ErrInvalidProvider.Error(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()
			require.Equal(t, tt.want, status.Code(err), "err: %v", err)
			require.Contains(t, status.Convert(err).Message(), tt.wantMsg)
		})
	}
}

// createAccount creates an account named name with adminCtx, a global
// admin's context, and returns its ID.
func createAccount(t *testing.T, conn *grpc.ClientConn, adminCtx context.Context, name string) string {
	t.Helper()

	resp, err := accounts.NewAccountsServiceClient(conn).Create(adminCtx, accounts.CreateRequest_builder{Name: new(name)}.Build())
	require.NoError(t, err)
	return resp.GetAccount().GetId()
}

// providerSpec returns a valid spec for issuer.
func providerSpec(issuer string) *identityv1.ProviderSpec {
	return identityv1.ProviderSpec_builder{
		Issuer:           new(issuer),
		Audience:         new("tmprl-connector"),
		RequireRoleClaim: new(true),
		RoleClaims: []*identityv1.RoleClaim{
			identityv1.RoleClaim_builder{Name: new("groups"), Value: new("staff"), Role: identityv1.Role_ROLE_MEMBER.Enum()}.Build(),
			identityv1.RoleClaim_builder{Name: new("groups"), Value: new("owners"), Role: identityv1.Role_ROLE_ADMIN.Enum()}.Build(),
		},
	}.Build()
}

// requireSpec fails t unless got equals want.
func requireSpec(t *testing.T, want, got *identityv1.ProviderSpec) {
	t.Helper()

	require.True(t, proto.Equal(want, got), "want spec %v, got %v", want, got)
}

func TestAProviderCreatedThroughTheAPISignsUsersIn(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	initech := identitytest.NewIssuer(t)

	// Load providers from the store itself, as production does, reloading
	// quickly. The global admin's platform provider is added to it.
	cfg := config(t, env, issuers)
	cfg.Issuers = cfg.Store
	cfg.OIDCHTTPClient = identitytest.HTTPClient(issuers.Platform, initech)
	cfg.TrustReloadInterval = 20 * time.Millisecond
	_, err := cfg.Store.Bootstrap(t.Context(), store.IdentityProviderSpec{
		Issuer:           issuers.Platform.URL,
		Audience:         servertest.Audience,
		RequireRoleClaim: true,
		RoleClaims:       []identity.RoleClaim{{Name: "groups", Value: "tmprl-platform-admins", Role: identity.RoleAdmin}},
	})
	require.NoError(t, err)

	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	adminCtx := servertest.TokenContext(t, issuers.GlobalAdmin(t))
	acct := createAccount(t, conn, adminCtx, "Initech")
	userCtx := servertest.TokenContext(t, initech.Mint(t, map[string]any{
		"aud": servertest.Audience, "sub": "peter", "groups": []string{"owners"},
	}))
	client := identityv1.NewIdentityServiceClient(conn)

	_, err = client.ListProviders(userCtx, identityv1.ListProvidersRequest_builder{}.Build())
	require.Equal(t, codes.Unauthenticated, status.Code(err), "before it's registered: %v", err)

	spec := providerSpec(initech.URL)
	spec.SetAudience(servertest.Audience)
	spec.SetRequireRoleClaim(false)
	_, err = identityadmin.NewIdentityAdminServiceClient(conn).CreateProvider(adminCtx,
		identityadmin.CreateProviderRequest_builder{AccountId: new(acct), Spec: spec}.Build())
	require.NoError(t, err)

	var listed *identityv1.ListProvidersResponse
	require.Eventually(t, func() bool {
		listed, err = client.ListProviders(userCtx, identityv1.ListProvidersRequest_builder{}.Build())
		return err == nil
	}, 5*time.Second, 20*time.Millisecond, "the new provider's users never got in")
	require.Len(t, listed.GetProviders(), 1)
	require.Equal(t, acct, listed.GetProviders()[0].GetAccountId(), "the user acts for the provider's account")
}
