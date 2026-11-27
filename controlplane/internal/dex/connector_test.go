package dex_test

import (
	"cmp"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestEncodeConfig(t *testing.T) {
	t.Parallel()

	t.Run("encodes the OIDC config and the tmprl block", func(t *testing.T) {
		t.Parallel()

		data, err := dex.EncodeConfig(fullSpec(), "https://dex.example.com/callback")
		require.NoError(t, err)

		var got map[string]any
		require.NoError(t, json.Unmarshal(data, &got))

		require.Equal(t, "https://idp.example.com", got["issuer"])
		require.Equal(t, "client-1", got["clientID"])
		require.Equal(t, "s3cret", got["clientSecret"])
		require.Equal(t, "https://dex.example.com/callback", got["redirectURI"])
		require.Equal(t, []any{"openid", "email", "groups"}, got["scopes"])
		require.Equal(t, true, got["insecureEnableGroups"])
		require.Equal(t, map[string]any{
			"newGroupFromClaims": []any{map[string]any{
				"claims":         []any{"hd"},
				"delimiter":      ":",
				"clearDelimiter": true,
				"prefix":         "hd",
			}},
		}, got["claimModifications"])
		require.Equal(t, map[string]any{
			"requireRoleClaim": true,
			"roleClaims": []any{map[string]any{
				"name": "groups", "value": "tmprl-owners", "role": "admin",
			}},
		}, got["tmprl"])
		require.NotContains(t, got, "rootCAs")
	})

	t.Run("round-trips through decode without the secret", func(t *testing.T) {
		t.Parallel()

		spec := fullSpec()
		data, err := dex.EncodeConfig(spec, "https://dex.example.com/callback")
		require.NoError(t, err)

		got, err := dex.DecodeConnector("acme1.abc", "oidc", spec.Name, data)
		require.NoError(t, err)

		want := spec
		want.OIDC.ClientSecret = ""
		require.Equal(t, dex.Connector{ID: "acme1.abc", AccountID: "acme1", Spec: want}, got)
	})
}

func TestDecodeConnectorFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		id     string
		typ    string
		config string
	}{
		{
			name:   "a connector of another type",
			id:     "acme1.abc",
			typ:    "mockCallback",
			config: `{"tmprl":{"requireRoleClaim":false,"roleClaims":[]}}`,
		},
		{name: "no tmprl block", id: "acme1.abc", config: `{"issuer":"https://idp.example.com"}`},
		{name: "a tmprl block that isn't an object", id: "acme1.abc", config: `{"tmprl":"admin"}`},
		{
			name:   "an unknown key in the tmprl block",
			id:     "acme1.abc",
			config: `{"tmprl":{"requireRoleClaim":false,"roleClaims":[],"grantAll":true}}`,
		},
		{
			name:   "a role claim granting global admin",
			id:     "acme1.abc",
			config: `{"tmprl":{"roleClaims":[{"name":"groups","value":"a","role":"globalAdmin"}]}}`,
		},
		{
			name:   "a role claim with no role",
			id:     "acme1.abc",
			config: `{"tmprl":{"roleClaims":[{"name":"groups","value":"a","role":""}]}}`,
		},
		{name: "an ID with no account prefix", id: "local", config: `{"tmprl":{}}`},
		{name: "an ID whose prefix isn't an account ID", id: "Acme.x", config: `{"tmprl":{}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Every other case is an oidc connector, so it fails for its own reason.
			_, err := dex.DecodeConnector(tt.id, cmp.Or(tt.typ, "oidc"), "Acme SSO", []byte(tt.config))
			require.Error(t, err)
		})
	}
}

func TestIDs(t *testing.T) {
	t.Parallel()

	require.Equal(t, "acme1.abc", dex.ConnectorID("acme1", "abc"))
	require.Equal(t, "acct-acme1", dex.ClientID("acme1"))

	account, ok := dex.AccountFromConnectorID("acme1.abc")
	require.True(t, ok)
	require.Equal(t, "acme1", account)

	for _, id := range []string{"local", ".abc", "acme1.", "Acme.abc"} {
		account, ok := dex.AccountFromConnectorID(id)
		require.False(t, ok, id)
		require.Empty(t, account, id)
	}
}

// fullSpec sets every field, so encoding and round-trip tests notice a
// dropped one.
func fullSpec() dex.ConnectorSpec {
	return dex.ConnectorSpec{
		Name: "Acme SSO",
		OIDC: dex.OIDCConnector{
			Issuer:               "https://idp.example.com",
			ClientID:             "client-1",
			ClientSecret:         "s3cret",
			Scopes:               []string{"openid", "email", "groups"},
			InsecureEnableGroups: true,
			GroupsFromClaims: []dex.GroupFromClaims{{
				Claims:         []string{"hd"},
				Delimiter:      ":",
				ClearDelimiter: true,
				Prefix:         "hd",
			}},
		},
		RequireRoleClaim: true,
		RoleClaims:       []identity.RoleClaim{{Name: "groups", Value: "tmprl-owners", Role: identity.RoleAdmin}},
	}
}
