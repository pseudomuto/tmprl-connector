package api_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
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
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// acmeAccountID is the account servertest.Broker's acme tokens belong to.
// config creates it in the store.
const acmeAccountID = servertest.AcmeAccountID

// errLookup is what fakeResolver fails with, shaped like a real resolver
// error that names the cluster's DNS server.
var errLookup = errors.New("lookup missing.example.com on 10.96.0.10:53: no such host")

// fakeResolver resolves the hosts in addrs to their address, fails the ones
// in failing with errLookup, and resolves every other host to a public
// address, so a test can make an issuer look internal or unresolvable.
type fakeResolver struct {
	addrs   map[string]netip.Addr
	failing map[string]bool
}

// Validation rules are tested next to the protos, and Dex's semantics in
// dex. These tests cover the handlers: that each service acts on the right
// account and maps errors to the right codes.
//
// Tests share one Dex, so a test that lists or counts connectors of a fixed
// account (acmeco, platform), or changes the platform's, uses a Dex of its
// own (isolatedDex). Others use accounts they create, whose IDs are random.

func TestIdentityServiceManagesOwnProviders(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	cfg.Dex = isolatedDex(t)
	addr := startServer(t, cfg)
	client := identityv1.NewIdentityServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, broker.AccountAdmin(t))

	spec := providerSpec("https://idp.acme.example.com")
	created, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: spec}.Build())
	require.NoError(t, err)
	p := created.GetProvider()
	require.True(t, strings.HasPrefix(p.GetId(), acmeAccountID+"."), "id %q", p.GetId())
	require.Equal(t, acmeAccountID, p.GetAccountId())
	requireSpec(t, withoutSecret(spec), p.GetSpec())

	got, err := client.GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: new(p.GetId())}.Build())
	require.NoError(t, err)
	require.True(t, proto.Equal(p, got.GetProvider()), "got %v", got.GetProvider())

	listed, err := client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
	require.NoError(t, err)
	require.Len(t, listed.GetProviders(), 1)
	require.True(t, proto.Equal(p, listed.GetProviders()[0]), "got %v", listed.GetProviders()[0])

	// Same issuer and client ID, so the empty secret keeps the stored one.
	changed := withoutSecret(spec)
	changed.SetName("Acme Okta")
	changed.SetRequireRoleClaim(false)
	changed.SetRoleClaims([]*identityv1.RoleClaim{
		identityv1.RoleClaim_builder{Name: new("email"), Value: new("root@acme.example.com"), Role: identityv1.Role_ROLE_ADMIN.Enum()}.Build(),
	})
	updated, err := client.UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{Id: new(p.GetId()), Spec: changed}.Build())
	require.NoError(t, err)
	require.Equal(t, p.GetId(), updated.GetProvider().GetId())
	require.Equal(t, acmeAccountID, updated.GetProvider().GetAccountId())
	requireSpec(t, changed, updated.GetProvider().GetSpec())

	got, err = client.GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: new(p.GetId())}.Build())
	require.NoError(t, err)
	requireSpec(t, changed, got.GetProvider().GetSpec())

	deleted, err := client.DeleteProvider(ctx, identityv1.DeleteProviderRequest_builder{Id: new(p.GetId())}.Build())
	require.NoError(t, err)
	require.Equal(t, p.GetId(), deleted.GetProvider().GetId())
	requireSpec(t, changed, deleted.GetProvider().GetSpec())

	_, err = client.GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: new(p.GetId())}.Build())
	require.Equal(t, codes.NotFound, status.Code(err), "getting a deleted provider: %v", err)

	listed, err = client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
	require.NoError(t, err)
	require.Empty(t, listed.GetProviders())
}

func TestIdentityServiceIsScopedToTheCallersAccount(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	cfg.Dex = isolatedDex(t)
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	adminCtx := servertest.TokenContext(t, broker.GlobalAdmin(t))

	theirs, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
		AccountId: new(identity.PlatformAccountID), Spec: providerSpec("https://idp.platform.example.com"),
	}.Build())
	require.NoError(t, err)
	id := theirs.GetProvider().GetId()

	client := identityv1.NewIdentityServiceClient(conn)
	ctx := servertest.TokenContext(t, broker.AccountAdmin(t))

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
		t.Run(tt.name+" of the platform's provider isn't found", func(t *testing.T) {
			resp, err := tt.call()
			require.Equal(t, codes.NotFound, status.Code(err), "err: %v", err)
			require.Nil(t, resp, "no data from another account")
		})
	}

	t.Run("list leaves out the platform's provider", func(t *testing.T) {
		listed, err := client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
		require.NoError(t, err)
		require.Empty(t, listed.GetProviders())
	})

	t.Run("the platform's provider is unchanged", func(t *testing.T) {
		got, err := admin.GetProvider(adminCtx, identityadmin.GetProviderRequest_builder{
			AccountId: new(identity.PlatformAccountID), Id: new(id),
		}.Build())
		require.NoError(t, err)
		require.True(t, proto.Equal(theirs.GetProvider(), got.GetProvider()), "got %v", got.GetProvider())
	})
}

func TestIdentityAdminServiceManagesAnyAccount(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker))
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityadmin.NewIdentityAdminServiceClient(conn)
	ctx := servertest.TokenContext(t, broker.GlobalAdmin(t))

	acct := createAccount(t, conn, ctx, "Initech")
	spec := providerSpec("https://idp.initech.example.com")
	created, err := client.CreateProvider(ctx, identityadmin.CreateProviderRequest_builder{AccountId: new(acct), Spec: spec}.Build())
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(created.GetProvider().GetId(), acct+"."), "id %q", created.GetProvider().GetId())
	require.Equal(t, acct, created.GetProvider().GetAccountId())
	requireSpec(t, withoutSecret(spec), created.GetProvider().GetSpec())

	listed, err := client.ListProviders(ctx, identityadmin.ListProvidersRequest_builder{AccountId: new(acct)}.Build())
	require.NoError(t, err)
	require.Len(t, listed.GetProviders(), 1)
	require.True(t, proto.Equal(created.GetProvider(), listed.GetProviders()[0]), "got %v", listed.GetProviders()[0])

	// A new issuer needs the secret again.
	changed := providerSpec("https://new.initech.example.com")
	updated, err := client.UpdateProvider(ctx, identityadmin.UpdateProviderRequest_builder{
		AccountId: new(acct), Id: new(created.GetProvider().GetId()), Spec: changed,
	}.Build())
	require.NoError(t, err)
	requireSpec(t, withoutSecret(changed), updated.GetProvider().GetSpec())

	got, err := client.GetProvider(ctx, identityadmin.GetProviderRequest_builder{
		AccountId: new(acct), Id: new(created.GetProvider().GetId()),
	}.Build())
	require.NoError(t, err)
	require.True(t, proto.Equal(updated.GetProvider(), got.GetProvider()), "got %v", got.GetProvider())

	_, err = client.DeleteProvider(ctx, identityadmin.DeleteProviderRequest_builder{
		AccountId: new(acct), Id: new(created.GetProvider().GetId()),
	}.Build())
	require.NoError(t, err)

	listed, err = client.ListProviders(ctx, identityadmin.ListProvidersRequest_builder{AccountId: new(acct)}.Build())
	require.NoError(t, err)
	require.Empty(t, listed.GetProviders())
}

func TestIdentityProviderWritesTakeEffectRightAway(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	cfg.Broker = nil // read the registrations from Dex
	cfg.Dex = isolatedDex(t)
	// No periodic reload during the test, so only the writes' own reloads
	// can change who signs in.
	cfg.TrustReloadInterval = time.Hour
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	adminCtx := servertest.TokenContext(t, bootstrapAdmin(t, broker))

	created, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
		AccountId: new(acmeAccountID), Spec: providerSpec("https://idp.acme.example.com"),
	}.Build())
	require.NoError(t, err)
	id := created.GetProvider().GetId()
	ctx := servertest.TokenContext(t, acmeOwner(t, broker, id))
	client := identityv1.NewIdentityServiceClient(conn)

	t.Run("a provider created through the API signs users in", func(t *testing.T) {
		listed, err := client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
		require.NoError(t, err)
		require.Len(t, listed.GetProviders(), 1)
		require.Equal(t, id, listed.GetProviders()[0].GetId())
	})

	t.Run("once it's deleted, its users are unauthenticated", func(t *testing.T) {
		_, err := admin.DeleteProvider(adminCtx, identityadmin.DeleteProviderRequest_builder{
			AccountId: new(acmeAccountID), Id: new(id),
		}.Build())
		require.NoError(t, err)

		_, err = client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
		require.Equal(t, codes.Unauthenticated, status.Code(err), "err: %v", err)
	})
}

func TestIdentityServicesKeepThePlatformsLastAdminProvider(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	cfg.Dex = isolatedDex(t)
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityv1.NewIdentityServiceClient(conn)
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	adminCtx := servertest.TokenContext(t, broker.GlobalAdmin(t))

	create := func(issuer string) *identityv1.Provider {
		resp, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
			AccountId: new(identity.PlatformAccountID), Spec: providerSpec(issuer),
		}.Build())
		require.NoError(t, err)
		return resp.GetProvider()
	}
	deleteIt := func(id string) error {
		_, err := admin.DeleteProvider(adminCtx, identityadmin.DeleteProviderRequest_builder{
			AccountId: new(identity.PlatformAccountID), Id: new(id),
		}.Build())
		return err
	}
	demote := func(id string) error {
		memberOnly := withoutSecret(providerSpec("https://idp.platform.example.com"))
		memberOnly.SetRoleClaims([]*identityv1.RoleClaim{
			identityv1.RoleClaim_builder{Name: new("groups"), Value: new("ops"), Role: identityv1.Role_ROLE_MEMBER.Enum()}.Build(),
		})
		_, err := admin.UpdateProvider(adminCtx, identityadmin.UpdateProviderRequest_builder{
			AccountId: new(identity.PlatformAccountID), Id: new(id), Spec: memberOnly,
		}.Build())
		return err
	}
	requireRefused := func(t *testing.T, err error) {
		t.Helper()
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "err: %v", err)
		require.Contains(t, status.Convert(err).Message(), "admin role claim")
	}

	// The bootstrap connector isolatedDex put there is the platform's only
	// provider.
	got, err := admin.GetProvider(adminCtx, identityadmin.GetProviderRequest_builder{
		AccountId: new(identity.PlatformAccountID), Id: new(bootstrapConnectorID),
	}.Build())
	require.NoError(t, err)
	last := got.GetProvider()

	t.Run("the admin service can't delete the only admin provider", func(t *testing.T) {
		requireRefused(t, deleteIt(last.GetId()))
	})

	t.Run("the admin service can't strip its admin claim", func(t *testing.T) {
		requireRefused(t, demote(last.GetId()))
	})

	t.Run("a global admin can't delete it as the platform's account admin", func(t *testing.T) {
		_, err := client.DeleteProvider(adminCtx, identityv1.DeleteProviderRequest_builder{Id: new(last.GetId())}.Build())
		requireRefused(t, err)
	})

	t.Run("the refused writes left it unchanged", func(t *testing.T) {
		got, err := admin.GetProvider(adminCtx, identityadmin.GetProviderRequest_builder{
			AccountId: new(identity.PlatformAccountID), Id: new(last.GetId()),
		}.Build())
		require.NoError(t, err)
		require.True(t, proto.Equal(last, got.GetProvider()), "got %v", got.GetProvider())
	})

	t.Run("with a second admin provider, both are allowed", func(t *testing.T) {
		create("https://idp2.platform.example.com")

		require.NoError(t, demote(last.GetId()))
		require.NoError(t, deleteIt(last.GetId()))
	})
}

func TestIdentityServicesMapErrors(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	dexCfg := dextest.Config(t)
	dexCfg.Resolver = fakeResolver{
		addrs:   map[string]netip.Addr{"internal.example.com": netip.MustParseAddr("10.0.0.1")},
		failing: map[string]bool{"missing.example.com": true},
	}
	// The broker's own host, as an https issuer a connector might name.
	brokerIssuer := "https://" + strings.TrimPrefix(dexCfg.Issuer, "http://") + "/auth"
	cfg.Dex = dialDex(t, dexCfg)
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))
	client := identityv1.NewIdentityServiceClient(conn)
	admin := identityadmin.NewIdentityAdminServiceClient(conn)
	ctx := servertest.TokenContext(t, broker.AccountAdmin(t))
	adminCtx := servertest.TokenContext(t, broker.GlobalAdmin(t))

	gone := createAccount(t, conn, adminCtx, "Gone")
	_, err := accounts.NewAccountsServiceClient(conn).Delete(adminCtx, accounts.DeleteRequest_builder{Id: new(gone)}.Build())
	require.NoError(t, err)

	acme := createAccount(t, conn, adminCtx, "Acme")
	noSecret := withoutSecret(providerSpec("https://idp.acme.example.com"))

	tests := []struct {
		name    string
		call    func() error
		want    codes.Code
		wantMsg string
		// exact requires the message to be exactly wantMsg, and notMsg
		// must appear nowhere in it.
		exact  bool
		notMsg string
	}{
		{
			name: "an unknown account isn't found",
			call: func() error {
				_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
					AccountId: new("nosuchacct"), Spec: providerSpec("https://unknown.example.com"),
				}.Build())
				return err
			},
			want:    codes.NotFound,
			wantMsg: `account "nosuchacct" not found`,
		},
		{
			name: "listing an unknown account isn't found",
			call: func() error {
				_, err := admin.ListProviders(adminCtx, identityadmin.ListProvidersRequest_builder{AccountId: new("nosuchacct")}.Build())
				return err
			},
			want:    codes.NotFound,
			wantMsg: `account "nosuchacct" not found`,
		},
		{
			name: "an unknown provider isn't found",
			call: func() error {
				_, err := client.GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: new(acmeAccountID + ".nosuchid")}.Build())
				return err
			},
			want:    codes.NotFound,
			wantMsg: "identity provider",
		},
		{
			name: "creating for a deleted account fails its precondition",
			call: func() error {
				_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
					AccountId: new(gone), Spec: providerSpec("https://gone.example.com"),
				}.Build())
				return err
			},
			want:    codes.FailedPrecondition,
			wantMsg: "deleted",
		},
		{
			name: "a deleted account's providers are still readable",
			call: func() error {
				_, err := admin.ListProviders(adminCtx, identityadmin.ListProvidersRequest_builder{AccountId: new(gone)}.Build())
				return err
			},
			want: codes.OK,
		},
		{
			name: "an issuer resolving to an internal address is invalid",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{
					Spec: providerSpec("https://internal.example.com"),
				}.Build())
				return err
			},
			want:    codes.InvalidArgument,
			wantMsg: "issuer must resolve only to public addresses",
			exact:   true,
			notMsg:  "10.0.0.1",
		},
		{
			name: "an issuer on the broker's own host is invalid",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{
					Spec: providerSpec(brokerIssuer),
				}.Build())
				return err
			},
			want:    codes.InvalidArgument,
			wantMsg: "issuer can't be this service's own identity broker",
			exact:   true,
			notMsg:  "public addresses",
		},
		{
			name: "an issuer on the broker's own host is invalid for an admin too",
			call: func() error {
				_, err := admin.CreateProvider(adminCtx, identityadmin.CreateProviderRequest_builder{
					AccountId: new(acme),
					Spec:      providerSpec(brokerIssuer),
				}.Build())
				return err
			},
			want:    codes.InvalidArgument,
			wantMsg: "issuer can't be this service's own identity broker",
			exact:   true,
		},
		{
			name: "an issuer whose host can't be resolved is invalid",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{
					Spec: providerSpec("https://missing.example.com"),
				}.Build())
				return err
			},
			want:    codes.InvalidArgument,
			wantMsg: "issuer host could not be resolved",
			exact:   true,
			notMsg:  errLookup.Error(),
		},
		{
			name: "a create without a client secret is invalid",
			call: func() error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: noSecret}.Build())
				return err
			},
			want:    codes.InvalidArgument,
			wantMsg: "clientSecret",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.call()
			require.Equal(t, tt.want, status.Code(err), "err: %v", err)
			msg := status.Convert(err).Message()
			if tt.exact {
				require.Equal(t, tt.wantMsg, msg)
			} else {
				require.Contains(t, msg, tt.wantMsg)
			}
			if tt.notMsg != "" {
				require.NotContains(t, msg, tt.notMsg)
			}
		})
	}
}

func TestIdentityServicesBoundDexCallsUnderTheAccountLock(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	cfg.Dex = dialDex(t, dextest.Hung(t))
	cfg.DexCallTimeout = 200 * time.Millisecond
	addr := startServer(t, cfg)
	client := identityv1.NewIdentityServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, broker.AccountAdmin(t))

	tests := []struct {
		name    string
		call    func(context.Context) error
		wantMsg string
	}{
		{
			name:    "a read Dex never answers is unavailable",
			wantMsg: "listing identity providers timed out",
			call: func(ctx context.Context) error {
				_, err := client.ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
				return err
			},
		},
		{
			name:    "a write Dex never answers is unavailable",
			wantMsg: "creating identity provider timed out",
			call: func(ctx context.Context) error {
				_, err := client.CreateProvider(ctx, identityv1.CreateProviderRequest_builder{
					Spec: providerSpec("https://idp.acme.example.com"),
				}.Build())
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The subtests take the same account's lock, so they run in
			// turn: each must find it free.
			callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()

			start := time.Now()
			err := tt.call(callCtx)
			elapsed := time.Since(start)

			require.Less(t, elapsed, 2*time.Second, "the call waited for the caller's deadline: %v", err)
			require.Equal(t, codes.Unavailable, status.Code(err), "err: %v", err)
			require.Equal(t, tt.wantMsg, status.Convert(err).Message())

			// The lock's transaction ended with the call, so the
			// account's next write isn't stuck behind it.
			lockCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			require.NoError(t, cfg.Store.WithAccount(lockCtx, acmeAccountID, true,
				func(context.Context) error { return nil }))
		})
	}
}

func (r fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if r.failing[host] {
		return nil, errLookup
	}
	if a, ok := r.addrs[host]; ok {
		return []netip.Addr{a}, nil
	}

	return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
}

// createAccount creates an account named name with adminCtx, a global
// admin's context, and returns its ID.
func createAccount(t *testing.T, conn *grpc.ClientConn, adminCtx context.Context, name string) string {
	t.Helper()

	resp, err := accounts.NewAccountsServiceClient(conn).Create(adminCtx, accounts.CreateRequest_builder{Name: new(name)}.Build())
	require.NoError(t, err)
	return resp.GetAccount().GetId()
}

// isolatedDex returns a client for a Dex of t's own, holding nothing but
// the platform's bootstrap connector (see putPlatformConnector), which a
// server needs to start.
func isolatedDex(t *testing.T) *dex.Client {
	t.Helper()

	d := dialDex(t, dextest.Isolated(t))
	putPlatformConnector(t, d)
	return d
}

// dialDex dials the Dex cfg names, closing the client when t finishes.
func dialDex(t *testing.T, cfg dex.Config) *dex.Client {
	t.Helper()

	c, err := dex.Dial(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	return c
}

// providerSpec returns a valid spec for issuer, with every field set, the
// way the server reports one, plus a client secret.
func providerSpec(issuer string) *identityv1.ProviderSpec {
	return identityv1.ProviderSpec_builder{
		Name: new("Acme SSO"),
		Oidc: identityv1.OIDCConnector_builder{
			Issuer:               new(issuer),
			ClientId:             new("tmprl-connector"),
			ClientSecret:         new("s3cret"),
			Scopes:               []string{"openid", "email"},
			InsecureEnableGroups: new(true),
			GroupsFromClaims: []*identityv1.OIDCConnector_GroupFromClaims{
				identityv1.OIDCConnector_GroupFromClaims_builder{
					Claims:         []string{"hd"},
					Delimiter:      new(":"),
					ClearDelimiter: new(false),
					Prefix:         new("hd"),
				}.Build(),
			},
		}.Build(),
		RequireRoleClaim: new(true),
		RoleClaims: []*identityv1.RoleClaim{
			identityv1.RoleClaim_builder{Name: new("groups"), Value: new("staff"), Role: identityv1.Role_ROLE_MEMBER.Enum()}.Build(),
			identityv1.RoleClaim_builder{Name: new("groups"), Value: new("owners"), Role: identityv1.Role_ROLE_ADMIN.Enum()}.Build(),
		},
	}.Build()
}

// withoutSecret returns a copy of spec with no client secret, which is how
// the server reports it.
func withoutSecret(spec *identityv1.ProviderSpec) *identityv1.ProviderSpec {
	out := proto.CloneOf(spec)
	out.GetOidc().ClearClientSecret()
	return out
}

// requireSpec fails t unless got equals want.
func requireSpec(t *testing.T, want, got *identityv1.ProviderSpec) {
	t.Helper()

	require.True(t, proto.Equal(want, got), "want spec %v, got %v", want, got)
}
