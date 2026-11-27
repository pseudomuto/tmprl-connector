package dex_test

import (
	"context"
	"errors"
	"testing"

	dexapi "github.com/dexidp/dex/api/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

type (
	// listAPI is a Dex API that serves fixed clients and connectors.
	listAPI struct {
		dexapi.DexClient

		clients    []*dexapi.ClientInfo
		connectors []*dexapi.Connector
	}
)

func TestRegistrations(t *testing.T) {
	t.Parallel()

	t.Run("maps accounts' clients and connectors and skips ignored ones", func(t *testing.T) {
		t.Parallel()

		// A Dex of its own: other tests put connectors in the shared one that
		// would fail an all-or-nothing load.
		cfg := dextest.Isolated(t)
		c, err := dex.Dial(t.Context(), cfg)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		account := dextest.NewAccountID(t)
		first, err := c.CreateConnector(t.Context(), account, connectorSpec("one"))
		require.NoError(t, err)
		secondSpec := connectorSpec("two")
		secondSpec.RequireRoleClaim = true
		second, err := c.CreateConnector(t.Context(), account, secondSpec)
		require.NoError(t, err)

		regs, err := c.Registrations(t.Context())
		require.NoError(t, err)

		require.Len(t, regs.Clients, 1)
		require.Equal(t, dex.ClientID(account), regs.Clients[0].ID)
		require.Equal(t, account, regs.Clients[0].AccountID)
		require.ElementsMatch(t, []string{first.ID, second.ID}, regs.Clients[0].AllowedConnectors)

		require.ElementsMatch(t, []identity.BrokerConnector{
			{ID: first.ID, AccountID: account, RoleClaims: first.Spec.RoleClaims},
			{ID: second.ID, AccountID: account, RequireRoleClaim: true, RoleClaims: second.Spec.RoleClaims},
		}, regs.Connectors, "the placeholder connector, local, is ignored")
	})

	t.Run("keeps an allowed ID that names no connector", func(t *testing.T) {
		t.Parallel()

		api := &listAPI{clients: []*dexapi.ClientInfo{{Id: "acct-acme1", AllowedConnectors: []string{"acme1.gone"}}}}
		regs, err := dex.NewClientWithAPI(api, dex.Config{}).Registrations(t.Context())
		require.NoError(t, err)
		require.Equal(t, []identity.BrokerClient{
			{ID: "acct-acme1", AccountID: "acme1", AllowedConnectors: []string{"acme1.gone"}},
		}, regs.Clients)
	})

	failures := []struct {
		name    string
		ignored []string
		api     *listAPI
	}{
		{
			name:    "a client listing an ignored connector",
			ignored: []string{"local"},
			api: &listAPI{
				clients:    []*dexapi.ClientInfo{{Id: "acct-acme1", AllowedConnectors: []string{"local"}}},
				connectors: []*dexapi.Connector{{Id: "local", Type: "local", Name: "Email"}},
			},
		},
		{
			name: "a client the control plane doesn't manage",
			api:  &listAPI{clients: []*dexapi.ClientInfo{{Id: "grafana"}}},
		},
		{
			name: "a connector of another type with an account's prefix",
			api: &listAPI{connectors: []*dexapi.Connector{{
				Id: "acme1.mock", Type: "mockCallback", Name: "mock",
				Config: []byte(`{"tmprl":{"requireRoleClaim":false,"roleClaims":[]}}`),
			}}},
		},
		{
			name: "a connector whose tmprl block won't decode",
			api: &listAPI{connectors: []*dexapi.Connector{{
				Id: "acme1.bad", Type: "oidc", Name: "bad",
				Config: []byte(`{"tmprl":{"roleClaims":[{"name":"groups","value":"a","role":"globalAdmin"}]}}`),
			}}},
		},
		{
			name: "an unlisted placeholder connector, since nothing is ignored by default",
			api:  &listAPI{connectors: []*dexapi.Connector{{Id: "local", Type: "local", Name: "Email"}}},
		},
	}
	for _, tt := range failures {
		t.Run("fails the load: "+tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := dex.NewClientWithAPI(tt.api, dex.Config{IgnoredConnectors: tt.ignored}).Registrations(t.Context())
			require.Error(t, err)
		})
	}
}

func TestNewSource(t *testing.T) {
	t.Parallel()

	api := &listAPI{
		clients: []*dexapi.ClientInfo{
			{Id: "acct-acme1", AllowedConnectors: []string{"acme1.okta"}},
			{Id: "acct-globex", AllowedConnectors: []string{"globex.entra"}},
		},
		connectors: []*dexapi.Connector{
			rawConnector(t, "acme1.okta"),
			rawConnector(t, "globex.entra"),
		},
	}
	c := dex.NewClientWithAPI(api, dex.Config{Issuer: "https://dex.example.com"})

	t.Run("keeps only active accounts", func(t *testing.T) {
		t.Parallel()

		source := dex.NewSource(c, func(context.Context) ([]string, error) { return []string{"acme1"}, nil })
		regs, err := source.BrokerRegistrations(t.Context())
		require.NoError(t, err)
		require.Equal(t, []identity.BrokerClient{
			{ID: "acct-acme1", AccountID: "acme1", AllowedConnectors: []string{"acme1.okta"}},
		}, regs.Clients)
		require.Len(t, regs.Connectors, 1)
		require.Equal(t, "acme1.okta", regs.Connectors[0].ID)
	})

	t.Run("fails when the active accounts can't be loaded", func(t *testing.T) {
		t.Parallel()

		source := dex.NewSource(c, func(context.Context) ([]string, error) { return nil, errors.New("db down") })
		_, err := source.BrokerRegistrations(t.Context())
		require.ErrorContains(t, err, "db down")
	})
}

func (a *listAPI) ListClients(context.Context, *dexapi.ListClientReq, ...grpc.CallOption) (*dexapi.ListClientResp, error) {
	return &dexapi.ListClientResp{Clients: a.clients}, nil
}

func (a *listAPI) ListConnectors(context.Context, *dexapi.ListConnectorReq, ...grpc.CallOption) (*dexapi.ListConnectorResp, error) {
	return &dexapi.ListConnectorResp{Connectors: a.connectors}, nil
}

// rawConnector is connector id as Dex stores it, encoded from a valid spec.
func rawConnector(t *testing.T, id string) *dexapi.Connector {
	t.Helper()

	config, err := dex.EncodeConfig(connectorSpec(id), "https://dex.example.com/callback")
	require.NoError(t, err)

	return &dexapi.Connector{Id: id, Type: "oidc", Name: id, Config: config}
}
