package dex_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

var errLookup = errors.New("no such host")

type (
	// fakeResolver answers from a map of host to addresses; a missing host
	// is an error.
	fakeResolver struct {
		addrs map[string][]string
		calls atomic.Int32
	}
)

func TestValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		change        func(*dex.ConnectorSpec)
		requireSecret bool
		wantErr       bool
	}{
		{name: "a complete spec is valid", change: func(*dex.ConnectorSpec) {}, requireSecret: true},
		{name: "an empty name", change: func(s *dex.ConnectorSpec) { s.Name = "" }, wantErr: true},
		{
			name:    "a name over 100 characters",
			change:  func(s *dex.ConnectorSpec) { s.Name = strings.Repeat("a", 101) },
			wantErr: true,
		},
		{
			name:    "a plain http issuer",
			change:  func(s *dex.ConnectorSpec) { s.OIDC.Issuer = "http://idp.example.com" },
			wantErr: true,
		},
		{name: "an empty client ID", change: func(s *dex.ConnectorSpec) { s.OIDC.ClientID = "" }, wantErr: true},
		{
			name:          "a missing secret on create",
			change:        func(s *dex.ConnectorSpec) { s.OIDC.ClientSecret = "" },
			requireSecret: true,
			wantErr:       true,
		},
		{
			name:   "a missing secret on update keeps the current one",
			change: func(s *dex.ConnectorSpec) { s.OIDC.ClientSecret = "" },
		},
		{
			name:    "a role claim on a claim Dex doesn't emit",
			change:  func(s *dex.ConnectorSpec) { s.RoleClaims[0].Name = "hd" },
			wantErr: true,
		},
		{
			name:    "a role claim with no value",
			change:  func(s *dex.ConnectorSpec) { s.RoleClaims[0].Value = "" },
			wantErr: true,
		},
		{
			name:    "a role claim granting global admin",
			change:  func(s *dex.ConnectorSpec) { s.RoleClaims[0].Role = identity.RoleGlobalAdmin },
			wantErr: true,
		},
		{
			name:    "a role claim granting no role",
			change:  func(s *dex.ConnectorSpec) { s.RoleClaims[0].Role = 0 },
			wantErr: true,
		},
		{
			name:    "requiring a role claim with none listed",
			change:  func(s *dex.ConnectorSpec) { s.RoleClaims = nil },
			wantErr: true,
		},
		{
			name:    "a groups-from-claims entry with no claims",
			change:  func(s *dex.ConnectorSpec) { s.OIDC.GroupsFromClaims[0].Claims = nil },
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			spec := fullSpec()
			tt.change(&spec)

			err := dex.Validate(spec, tt.requireSecret)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, dex.ErrInvalidSpec)
		})
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	t.Parallel()

	spec := fullSpec()
	spec.Name = ""
	spec.RoleClaims[0].Name = "hd"

	err := dex.Validate(spec, true)
	require.ErrorIs(t, err, dex.ErrInvalidSpec)
	require.ErrorContains(t, err, "name: ")
	require.ErrorContains(t, err, "roleClaims[0].name: ")
}

func TestOIDCConnectorValidate(t *testing.T) {
	t.Parallel()

	t.Run("doesn't require the client secret", func(t *testing.T) {
		t.Parallel()

		oidc := fullSpec().OIDC
		oidc.ClientSecret = ""
		require.NoError(t, oidc.Validate())
	})

	t.Run("requires a client ID", func(t *testing.T) {
		t.Parallel()

		oidc := fullSpec().OIDC
		oidc.ClientID = ""
		require.ErrorContains(t, oidc.Validate(), "clientID: ")
	})

	t.Run("checks each groups-from-claims entry", func(t *testing.T) {
		t.Parallel()

		oidc := fullSpec().OIDC
		oidc.GroupsFromClaims = append(oidc.GroupsFromClaims, dex.GroupFromClaims{Prefix: "x"})
		require.ErrorContains(t, oidc.Validate(), "groupsFromClaims[1].claims: ")
	})
}

func TestCheckIssuerHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		issuer  string
		allowed []string
		addrs   map[string][]string
		wantErr error
		noCalls bool
	}{
		{
			name:   "a host with only public addresses passes",
			issuer: "https://idp.example.com/tenant",
			addrs:  map[string][]string{"idp.example.com": {"203.0.113.10", "2001:db8::1"}},
		},
		{
			name:    "a host with a private address fails",
			issuer:  "https://idp.example.com",
			addrs:   map[string][]string{"idp.example.com": {"10.0.0.1"}},
			wantErr: dex.ErrForbiddenIssuer,
		},
		{
			name:    "a host with public and private addresses fails",
			issuer:  "https://idp.example.com",
			addrs:   map[string][]string{"idp.example.com": {"203.0.113.10", "169.254.169.254"}},
			wantErr: dex.ErrForbiddenIssuer,
		},
		{
			name:    "a host with no addresses fails",
			issuer:  "https://idp.example.com",
			addrs:   map[string][]string{"idp.example.com": {}},
			wantErr: dex.ErrForbiddenIssuer,
		},
		{
			name:    "a host the resolver can't find fails",
			issuer:  "https://missing.example.com",
			addrs:   map[string][]string{},
			wantErr: dex.ErrIssuerLookup,
		},
		{
			name:    "an internal IP literal fails without a lookup",
			issuer:  "https://127.0.0.1:8443",
			addrs:   map[string][]string{},
			wantErr: dex.ErrForbiddenIssuer,
			noCalls: true,
		},
		{
			name:    "an allowed private host passes, ignoring case",
			issuer:  "https://IdP.Internal:8443",
			allowed: []string{"idp.internal"},
			addrs:   map[string][]string{"idp.internal": {"10.0.0.1"}},
			noCalls: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeResolver{addrs: tt.addrs}
			err := dex.CheckIssuerHost(t.Context(), r, tt.issuer, tt.allowed)
			if tt.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.wantErr)
			}
			if tt.noCalls {
				require.Zero(t, r.calls.Load())
			}
		})
	}
}

func (r *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.calls.Add(1)

	strs, ok := r.addrs[strings.ToLower(host)]
	if !ok {
		return nil, errLookup
	}

	addrs := make([]netip.Addr, 0, len(strs))
	for _, s := range strs {
		addrs = append(addrs, netip.MustParseAddr(s))
	}

	return addrs, nil
}
