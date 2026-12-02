package dex_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	dexapi "github.com/dexidp/dex/api/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

var errUpdateClient = errors.New("update client exploded")

type (
	// fakeAPI is a Dex API whose client update always fails. Calls it
	// doesn't implement panic through the nil embedded interface.
	fakeAPI struct {
		dexapi.DexClient

		clients []*dexapi.ClientInfo
		created []string
		deleted []string
	}
)

func TestConnectors(t *testing.T) {
	t.Parallel()

	t.Run("creates a connector and allows it on the account's client", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		created, err := c.CreateConnector(t.Context(), account, connectorSpec("Acme"))
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(created.ID, account+"."), created.ID)
		require.Equal(t, account, created.AccountID)

		allowed, ok, err := c.AllowedConnectors(t.Context(), account)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []string{created.ID}, allowed)

		got, err := c.GetConnector(t.Context(), account, created.ID)
		require.NoError(t, err)
		require.Equal(t, created, got)
	})

	t.Run("put creates a connector with a chosen ID", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		id := account + ".bootstrap"
		put, err := c.PutConnector(t.Context(), id, connectorSpec("Acme"))
		require.NoError(t, err)
		require.Equal(t, id, put.ID)
		require.Equal(t, account, put.AccountID)
		require.Empty(t, put.Spec.OIDC.ClientSecret)

		got, err := c.GetConnector(t.Context(), account, id)
		require.NoError(t, err)
		require.Equal(t, put, got)

		allowed, ok, err := c.AllowedConnectors(t.Context(), account)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []string{id}, allowed)
	})

	t.Run("put replaces an existing connector", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		id := account + ".bootstrap"
		_, err := c.PutConnector(t.Context(), id, connectorSpec("Acme"))
		require.NoError(t, err)

		second := connectorSpec("Acme")
		second.OIDC.ClientSecret = "an0ther"
		second.RoleClaims = []identity.RoleClaim{{Name: "groups", Value: "tmprl-members", Role: identity.RoleMember}}
		_, err = c.PutConnector(t.Context(), id, second)
		require.NoError(t, err)

		list, err := c.ListConnectors(t.Context(), account)
		require.NoError(t, err)
		require.Len(t, list, 1)
		require.Equal(t, second.RoleClaims, list[0].Spec.RoleClaims)
		require.Contains(t, rawConfig(t, id), "an0ther")
		require.NotContains(t, rawConfig(t, id), "s3cret")

		allowed, _, err := c.AllowedConnectors(t.Context(), account)
		require.NoError(t, err)
		require.Equal(t, []string{id}, allowed, "a replace must not duplicate the allowed entry")
	})

	t.Run("put refuses an ID that isn't an account's", func(t *testing.T) {
		t.Parallel()

		c := dextest.NewClient(t)
		_, err := c.PutConnector(t.Context(), "local", connectorSpec("Acme"))
		require.ErrorIs(t, err, dex.ErrInvalidSpec)
	})

	t.Run("put requires the secret", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		spec := connectorSpec("Acme")
		spec.OIDC.ClientSecret = ""

		_, err := c.PutConnector(t.Context(), account+".bootstrap", spec)
		require.ErrorIs(t, err, dex.ErrInvalidSpec)
		require.Empty(t, rawIDs(t, account))
	})

	t.Run("never returns the client secret", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		created, err := c.CreateConnector(t.Context(), account, connectorSpec("Acme"))
		require.NoError(t, err)
		require.Empty(t, created.Spec.OIDC.ClientSecret)

		got, err := c.GetConnector(t.Context(), account, created.ID)
		require.NoError(t, err)
		require.Empty(t, got.Spec.OIDC.ClientSecret)

		list, err := c.ListConnectors(t.Context(), account)
		require.NoError(t, err)
		require.Len(t, list, 1)
		require.Empty(t, list[0].Spec.OIDC.ClientSecret)

		require.Contains(t, rawConfig(t, created.ID), "s3cret", "Dex should still hold the secret")
	})

	t.Run("keeps the secret when an update omits it", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		created, err := c.CreateConnector(t.Context(), account, connectorSpec("Acme"))
		require.NoError(t, err)

		spec := connectorSpec("Acme renamed")
		spec.OIDC.ClientSecret = ""
		updated, err := c.UpdateConnector(t.Context(), account, created.ID, spec)
		require.NoError(t, err)
		require.Equal(t, "Acme renamed", updated.Spec.Name)

		got, err := c.GetConnector(t.Context(), account, created.ID)
		require.NoError(t, err)
		require.Equal(t, "Acme renamed", got.Spec.Name)
		require.Contains(t, rawConfig(t, created.ID), "s3cret")
	})

	t.Run("an update that changes the issuer or client must resend the secret", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		created, err := c.CreateConnector(t.Context(), account, connectorSpec("Acme"))
		require.NoError(t, err)

		for name, change := range map[string]func(*dex.ConnectorSpec){
			"issuer":    func(s *dex.ConnectorSpec) { s.OIDC.Issuer = "https://attacker.example.com" },
			"client ID": func(s *dex.ConnectorSpec) { s.OIDC.ClientID = "client-2" },
		} {
			spec := connectorSpec("Acme")
			spec.OIDC.ClientSecret = ""
			change(&spec)

			_, err := c.UpdateConnector(t.Context(), account, created.ID, spec)
			require.ErrorIs(t, err, dex.ErrInvalidSpec, name)
		}

		got, err := c.GetConnector(t.Context(), account, created.ID)
		require.NoError(t, err)
		require.Equal(t, created, got, "a refused update must leave the connector alone")
	})

	t.Run("lists only the account's connectors", func(t *testing.T) {
		t.Parallel()

		c := dextest.NewClient(t)
		a, b := dextest.NewAccountID(t), dextest.NewAccountID(t)

		var wantA []string
		for _, name := range []string{"A one", "A two"} {
			created, err := c.CreateConnector(t.Context(), a, connectorSpec(name))
			require.NoError(t, err)
			wantA = append(wantA, created.ID)
		}
		createdB, err := c.CreateConnector(t.Context(), b, connectorSpec("B one"))
		require.NoError(t, err)

		listA, err := c.ListConnectors(t.Context(), a)
		require.NoError(t, err)
		require.ElementsMatch(t, wantA, ids(listA))
		require.IsNonDecreasing(t, ids(listA))

		listB, err := c.ListConnectors(t.Context(), b)
		require.NoError(t, err)
		require.Equal(t, []string{createdB.ID}, ids(listB))
	})

	t.Run("hides another account's connector", func(t *testing.T) {
		t.Parallel()

		c := dextest.NewClient(t)
		a, b := dextest.NewAccountID(t), dextest.NewAccountID(t)
		created, err := c.CreateConnector(t.Context(), a, connectorSpec("A"))
		require.NoError(t, err)

		_, err = c.GetConnector(t.Context(), b, created.ID)
		require.ErrorIs(t, err, dex.ErrNotFound)
		_, err = c.UpdateConnector(t.Context(), b, created.ID, connectorSpec("hijacked"))
		require.ErrorIs(t, err, dex.ErrNotFound)
		require.ErrorIs(t, c.DeleteConnector(t.Context(), b, created.ID), dex.ErrNotFound)

		got, err := c.GetConnector(t.Context(), a, created.ID)
		require.NoError(t, err)
		require.Equal(t, created, got)
	})

	t.Run("removes a deleted connector from the client", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		first, err := c.CreateConnector(t.Context(), account, connectorSpec("one"))
		require.NoError(t, err)
		second, err := c.CreateConnector(t.Context(), account, connectorSpec("two"))
		require.NoError(t, err)

		require.NoError(t, c.DeleteConnector(t.Context(), account, first.ID))

		allowed, ok, err := c.AllowedConnectors(t.Context(), account)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []string{second.ID}, allowed)

		_, err = c.GetConnector(t.Context(), account, first.ID)
		require.ErrorIs(t, err, dex.ErrNotFound)
	})

	t.Run("deletes the client with the account's last connector", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		created, err := c.CreateConnector(t.Context(), account, connectorSpec("only"))
		require.NoError(t, err)

		require.NoError(t, c.DeleteConnector(t.Context(), account, created.ID))

		_, ok, err := c.AllowedConnectors(t.Context(), account)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("rejects an invalid spec without touching Dex", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		spec := connectorSpec("Acme")
		spec.RoleClaims[0].Name = "hd"

		_, err := c.CreateConnector(t.Context(), account, spec)
		require.ErrorIs(t, err, dex.ErrInvalidSpec)
		require.Empty(t, rawIDs(t, account))
	})

	t.Run("rejects an issuer that resolves to an internal address", func(t *testing.T) {
		t.Parallel()

		cfg := dextest.Config(t)
		cfg.Resolver = &fakeResolver{addrs: map[string][]string{"idp.example.com": {"10.0.0.1"}}}
		c, err := dex.Dial(t.Context(), cfg)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		account := dextest.NewAccountID(t)

		_, err = c.CreateConnector(t.Context(), account, connectorSpec("Acme"))
		require.ErrorIs(t, err, dex.ErrForbiddenIssuer)
		require.Empty(t, rawIDs(t, account))
	})

	t.Run("a connector with a corrupt tmprl block fails the read", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		resp, err := dextest.RawClient(t).CreateConnector(t.Context(), &dexapi.CreateConnectorReq{
			Connector: &dexapi.Connector{
				Id:     account + ".bad",
				Type:   "oidc",
				Name:   "bad",
				Config: []byte(`{"issuer":"https://x","tmprl":{"roleClaims":[{"name":"groups","value":"a","role":"globalAdmin"}]}}`),
			},
		})
		require.NoError(t, err)
		require.False(t, resp.GetAlreadyExists())

		_, err = c.ListConnectors(t.Context(), account)
		require.Error(t, err)
	})

	t.Run("cleans up even when the request's context is cancelled", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{clients: []*dexapi.ClientInfo{
			{Id: dex.ClientID("acme1"), AllowedConnectors: []string{"acme1.seed"}},
		}}
		c := dex.NewClientWithAPI(api, dex.Config{
			Issuer:   "https://dex.example.com",
			Resolver: &fakeResolver{addrs: map[string][]string{"idp.example.com": {"203.0.113.10"}}},
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := c.CreateConnector(ctx, "acme1", connectorSpec("Acme"))
		require.ErrorIs(t, err, errUpdateClient)
		require.Len(t, api.created, 1)
		require.Equal(t, api.created, api.deleted)
	})

	t.Run("a connector of another type fails the read", func(t *testing.T) {
		t.Parallel()

		c, account := dextest.NewClient(t), dextest.NewAccountID(t)
		// mockCallback signs anyone in without credentials. With our prefix and
		// a valid tmprl block it must not pass for one of ours.
		resp, err := dextest.RawClient(t).CreateConnector(t.Context(), &dexapi.CreateConnectorReq{
			Connector: &dexapi.Connector{
				Id:     account + ".mock",
				Type:   "mockCallback",
				Name:   "mock",
				Config: []byte(`{"tmprl":{"requireRoleClaim":false,"roleClaims":[]}}`),
			},
		})
		require.NoError(t, err)
		require.False(t, resp.GetAlreadyExists())

		_, err = c.ListConnectors(t.Context(), account)
		require.ErrorContains(t, err, "mockCallback")
		_, err = c.GetConnector(t.Context(), account, account+".mock")
		require.ErrorContains(t, err, "mockCallback")
	})

	t.Run("removes the connector when the client can't be updated", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{clients: []*dexapi.ClientInfo{
			{Id: dex.ClientID("acme1"), AllowedConnectors: []string{"acme1.seed"}},
		}}
		c := dex.NewClientWithAPI(api, dex.Config{
			Issuer:   "https://dex.example.com",
			Resolver: &fakeResolver{addrs: map[string][]string{"idp.example.com": {"203.0.113.10"}}},
		})

		_, err := c.CreateConnector(t.Context(), "acme1", connectorSpec("Acme"))
		require.ErrorIs(t, err, errUpdateClient)
		require.Len(t, api.created, 1)
		require.Equal(t, api.created, api.deleted)
	})
}

func TestConnectorsRefuseTheBrokerAsIssuer(t *testing.T) {
	t.Parallel()

	// brokerClient dials the shared Dex as a broker whose public issuer is
	// cp.example.com and whose web endpoint is dex.tmprl-system.svc, listing
	// allowed as private hosts.
	brokerClient := func(t *testing.T, allowed []string) (*dex.Client, *fakeResolver) {
		t.Helper()

		r := &fakeResolver{addrs: map[string][]string{
			"idp.example.com":      {"203.0.113.10"},
			"cp.example.com":       {"203.0.113.20"},
			"dex.tmprl-system.svc": {"10.96.0.20"},
		}}
		cfg := dextest.Config(t)
		cfg.Issuer = "https://cp.example.com/auth"
		cfg.WebURL = "https://dex.tmprl-system.svc:5554/auth"
		cfg.AllowedPrivateHosts = allowed
		cfg.Resolver = r
		c, err := dex.Dial(t.Context(), cfg)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		return c, r
	}

	tests := []struct {
		name    string
		issuer  string
		allowed []string
	}{
		{name: "the public issuer's host", issuer: "https://cp.example.com/auth"},
		{
			name:    "the public issuer's host, even when listed",
			issuer:  "https://cp.example.com/auth",
			allowed: []string{"cp.example.com"},
		},
		{name: "the web endpoint's host", issuer: "https://dex.tmprl-system.svc:5554/auth"},
		{
			name:    "the web endpoint's host, even when listed",
			issuer:  "https://dex.tmprl-system.svc:5554/auth",
			allowed: []string{"dex.tmprl-system.svc"},
		},
		{name: "either host, ignoring case and port", issuer: "https://CP.Example.com:8443/other"},
		{name: "a host written with a trailing dot", issuer: "https://cp.example.com./auth"},
	}
	for _, tt := range tests {
		t.Run("create refuses "+tt.name, func(t *testing.T) {
			t.Parallel()

			c, r := brokerClient(t, tt.allowed)
			account := dextest.NewAccountID(t)
			spec := connectorSpec("Acme")
			spec.OIDC.Issuer = tt.issuer

			_, err := c.CreateConnector(t.Context(), account, spec)

			require.ErrorIs(t, err, dex.ErrBrokerIssuer)
			require.Zero(t, r.calls.Load(), "refused before the host was resolved")
			require.Empty(t, rawIDs(t, account))
		})
	}

	t.Run("put refuses the broker's host", func(t *testing.T) {
		t.Parallel()

		c, _ := brokerClient(t, []string{"dex.tmprl-system.svc"})
		account := dextest.NewAccountID(t)
		spec := connectorSpec("Acme")
		spec.OIDC.Issuer = "https://dex.tmprl-system.svc:5554/auth"

		_, err := c.PutConnector(t.Context(), dex.ConnectorID(account, "fixed"), spec)

		require.ErrorIs(t, err, dex.ErrBrokerIssuer)
		require.Empty(t, rawIDs(t, account))
	})

	t.Run("update refuses the broker's host and keeps the connector", func(t *testing.T) {
		t.Parallel()

		c, _ := brokerClient(t, nil)
		account := dextest.NewAccountID(t)
		created, err := c.CreateConnector(t.Context(), account, connectorSpec("Acme"))
		require.NoError(t, err)
		spec := connectorSpec("Acme")
		spec.OIDC.Issuer = "https://cp.example.com/auth"

		_, err = c.UpdateConnector(t.Context(), account, created.ID, spec)

		require.ErrorIs(t, err, dex.ErrBrokerIssuer)
		got, err := c.GetConnector(t.Context(), account, created.ID)
		require.NoError(t, err)
		require.Equal(t, "https://idp.example.com", got.Spec.OIDC.Issuer)
	})
}

func (f *fakeAPI) ListClients(context.Context, *dexapi.ListClientReq, ...grpc.CallOption) (*dexapi.ListClientResp, error) {
	return &dexapi.ListClientResp{Clients: f.clients}, nil
}

func (f *fakeAPI) CreateConnector(
	_ context.Context, in *dexapi.CreateConnectorReq, _ ...grpc.CallOption,
) (*dexapi.CreateConnectorResp, error) {
	f.created = append(f.created, in.GetConnector().GetId())
	return &dexapi.CreateConnectorResp{}, nil
}

func (f *fakeAPI) UpdateClient(context.Context, *dexapi.UpdateClientReq, ...grpc.CallOption) (*dexapi.UpdateClientResp, error) {
	return nil, errUpdateClient
}

func (f *fakeAPI) DeleteConnector(
	ctx context.Context, in *dexapi.DeleteConnectorReq, _ ...grpc.CallOption,
) (*dexapi.DeleteConnectorResp, error) {
	// Like a real gRPC call, a done context fails before anything happens.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.deleted = append(f.deleted, in.GetId())
	return &dexapi.DeleteConnectorResp{}, nil
}

// connectorSpec is a valid spec named name, whose issuer passes the test
// resolvers and whose secret is s3cret.
func connectorSpec(name string) dex.ConnectorSpec {
	return dex.ConnectorSpec{
		Name: name,
		OIDC: dex.OIDCConnector{
			Issuer:               "https://idp.example.com",
			ClientID:             "client-1",
			ClientSecret:         "s3cret",
			InsecureEnableGroups: true,
		},
		RoleClaims: []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
	}
}

// rawConfig returns the config Dex stores for connector id, read directly
// from Dex's API.
func rawConfig(t *testing.T, id string) string {
	t.Helper()

	resp, err := dextest.RawClient(t).ListConnectors(t.Context(), &dexapi.ListConnectorReq{})
	require.NoError(t, err)
	for _, conn := range resp.GetConnectors() {
		if conn.GetId() == id {
			return string(conn.GetConfig())
		}
	}
	require.FailNow(t, "connector not in Dex", id)

	return ""
}

// rawIDs returns the IDs of every connector in Dex with account's prefix.
func rawIDs(t *testing.T, account string) []string {
	t.Helper()

	resp, err := dextest.RawClient(t).ListConnectors(t.Context(), &dexapi.ListConnectorReq{})
	require.NoError(t, err)

	var out []string
	for _, conn := range resp.GetConnectors() {
		if strings.HasPrefix(conn.GetId(), account+".") {
			out = append(out, conn.GetId())
		}
	}

	return out
}

func ids(conns []dex.Connector) []string {
	out := make([]string, 0, len(conns))
	for _, c := range conns {
		out = append(out, c.ID)
	}

	return out
}
