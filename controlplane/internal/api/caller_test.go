package api_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// These tests check that the control plane serves caller.v1 to every
// signed-in user, and that it reports only the caller's own tenant.

func TestServerTellsCallersWhoTheyAre(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker))
	client := caller.NewCallerServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))

	tests := []struct {
		name      string
		token     string
		accountID string
		roles     []caller.Role
		subject   string
	}{
		{
			name:      "a member sees their account and the member role",
			token:     broker.AccountUser(t),
			accountID: acmeAccountID,
			roles:     []caller.Role{caller.Role_ROLE_MEMBER},
			subject:   "user",
		},
		{
			name:      "an account admin sees member and admin",
			token:     broker.AccountAdmin(t),
			accountID: acmeAccountID,
			roles:     []caller.Role{caller.Role_ROLE_MEMBER, caller.Role_ROLE_ADMIN},
			subject:   "owner",
		},
		{
			name:      "a global admin sees all three roles in the platform account",
			token:     broker.GlobalAdmin(t),
			accountID: identity.PlatformAccountID,
			roles:     []caller.Role{caller.Role_ROLE_MEMBER, caller.Role_ROLE_ADMIN, caller.Role_ROLE_GLOBAL_ADMIN},
			subject:   "op",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// A member's call succeeding also shows WhoAmI needs no admin role.
			resp, err := client.WhoAmI(servertest.TokenContext(t, tt.token), caller.WhoAmIRequest_builder{}.Build())
			require.NoError(t, err)
			require.Equal(t, tt.accountID, resp.GetAccountId())
			require.Equal(t, tt.roles, resp.GetRoles())
			require.Equal(t, tt.subject, resp.GetSubject())
		})
	}

	t.Run("the email and subject come from the token", func(t *testing.T) {
		t.Parallel()

		token := broker.Mint(t, servertest.AcmeClientID, servertest.AcmeConnectorID,
			map[string]any{"sub": "casey", "email": "casey@acme.example"})
		resp, err := client.WhoAmI(servertest.TokenContext(t, token), caller.WhoAmIRequest_builder{}.Build())
		require.NoError(t, err)
		require.Equal(t, "casey", resp.GetSubject())
		require.Equal(t, "casey@acme.example", resp.GetEmail())
	})

	t.Run("WhoAmI needs no admin role", func(t *testing.T) {
		t.Parallel()

		_, err := client.WhoAmI(servertest.TokenContext(t, broker.AccountUser(t)), caller.WhoAmIRequest_builder{}.Build())
		require.NoError(t, err, "a member's call isn't denied")
	})
}
