package identity_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
)

func validSpec() *identity.ProviderSpec {
	return identity.ProviderSpec_builder{
		Name: new("Acme SSO"),
		Oidc: identity.OIDCConnector_builder{
			Issuer:   new("https://idp.example.com"),
			ClientId: new("tmprl"),
		}.Build(),
	}.Build()
}

func TestProviderSpecValidationAccepts(t *testing.T) {
	t.Parallel()

	group := func(claims ...string) *identity.OIDCConnector_GroupFromClaims {
		return identity.OIDCConnector_GroupFromClaims_builder{Claims: claims}.Build()
	}

	tests := []struct {
		name string
		mut  func(s *identity.ProviderSpec)
	}{
		{name: "minimal spec", mut: func(*identity.ProviderSpec) {}},
		{name: "issuer with a path", mut: func(s *identity.ProviderSpec) { s.GetOidc().SetIssuer("https://idp.example.com/tenant/1") }},
		{name: "issuer with an Okta-style path", mut: func(s *identity.ProviderSpec) {
			s.GetOidc().SetIssuer("https://idp.example.com/oauth2/default")
		}},
		{name: "issuer with a tenant and version path", mut: func(s *identity.ProviderSpec) {
			s.GetOidc().SetIssuer("https://login.microsoftonline.com/0f4e2a1c-1111-2222-3333-444455556666/v2.0")
		}},
		{name: "name at 100 chars", mut: func(s *identity.ProviderSpec) { s.SetName(strings.Repeat("a", 100)) }},
		{name: "client ID at 255 chars", mut: func(s *identity.ProviderSpec) { s.GetOidc().SetClientId(strings.Repeat("a", 255)) }},
		{name: "client secret at 1024 chars", mut: func(s *identity.ProviderSpec) {
			s.GetOidc().SetClientSecret(strings.Repeat("a", 1024))
		}},
		{name: "20 scopes", mut: func(s *identity.ProviderSpec) {
			for range 20 {
				s.GetOidc().SetScopes(append(s.GetOidc().GetScopes(), "openid"))
			}
		}},
		{name: "10 groups from claims", mut: func(s *identity.ProviderSpec) {
			for range 10 {
				s.GetOidc().SetGroupsFromClaims(append(s.GetOidc().GetGroupsFromClaims(), group("hd")))
			}
		}},
		{name: "a full group from claims", mut: func(s *identity.ProviderSpec) {
			s.GetOidc().SetInsecureEnableGroups(true)
			s.GetOidc().SetGroupsFromClaims([]*identity.OIDCConnector_GroupFromClaims{
				identity.OIDCConnector_GroupFromClaims_builder{
					Claims:         []string{"hd"},
					Delimiter:      new(":"),
					ClearDelimiter: new(false),
					Prefix:         new("hd"),
				}.Build(),
			})
		}},
		{name: "no role claims without requiring one", mut: func(s *identity.ProviderSpec) {
			s.SetRequireRoleClaim(false)
			s.SetRoleClaims(nil)
		}},
		{name: "role claims on every claim Dex emits", mut: func(s *identity.ProviderSpec) {
			for _, name := range []string{"groups", "email", "email_verified"} {
				s.SetRoleClaims(append(s.GetRoleClaims(), identity.RoleClaim_builder{
					Name: new(name), Value: new("v"), Role: identity.Role_ROLE_MEMBER.Enum(),
				}.Build()))
			}
		}},
		{name: "50 role claims", mut: func(s *identity.ProviderSpec) {
			for range 50 {
				s.SetRoleClaims(append(s.GetRoleClaims(), identity.RoleClaim_builder{
					Name: new("groups"), Value: new("admins"), Role: identity.Role_ROLE_ADMIN.Enum(),
				}.Build()))
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := validSpec()
			tt.mut(s)
			require.NoError(t, protovalidate.Validate(s))
		})
	}
}

func TestProviderSpecValidationRejects(t *testing.T) {
	t.Parallel()

	claim := func(name, value string, role identity.Role) *identity.RoleClaim {
		return identity.RoleClaim_builder{Name: new(name), Value: new(value), Role: role.Enum()}.Build()
	}
	group := func(claims ...string) *identity.OIDCConnector_GroupFromClaims {
		return identity.OIDCConnector_GroupFromClaims_builder{Claims: claims}.Build()
	}
	issuer := func(iss string) func(s *identity.ProviderSpec) {
		return func(s *identity.ProviderSpec) { s.GetOidc().SetIssuer(iss) }
	}

	tests := []struct {
		name      string
		mut       func(s *identity.ProviderSpec)
		wantField string
	}{
		{name: "unset name", mut: func(s *identity.ProviderSpec) { s.ClearName() }, wantField: "name"},
		{name: "empty name", mut: func(s *identity.ProviderSpec) { s.SetName("") }, wantField: "name"},
		{name: "name over 100 chars", mut: func(s *identity.ProviderSpec) { s.SetName(strings.Repeat("a", 101)) }, wantField: "name"},
		{name: "no connector", mut: func(s *identity.ProviderSpec) { s.ClearConnector() }, wantField: "connector"},
		{name: "unset issuer", mut: func(s *identity.ProviderSpec) { s.GetOidc().ClearIssuer() }, wantField: "oidc"},
		{name: "empty issuer", mut: issuer(""), wantField: "oidc"},
		{name: "http issuer", mut: issuer("http://idp.example.com"), wantField: "oidc"},
		{name: "issuer with no host", mut: issuer("https://"), wantField: "oidc"},
		{name: "issuer that is not a URI", mut: issuer("not a uri"), wantField: "oidc"},
		{name: "issuer over 2048 chars", mut: issuer("https://idp.example.com/" + strings.Repeat("a", 2048)), wantField: "oidc"},
		{name: "issuer with user info", mut: issuer("https://user@idp.example.com"), wantField: "oidc"},
		{name: "issuer with user info and password", mut: issuer("https://user:pw@idp.example.com"), wantField: "oidc"},
		{name: "issuer with a query after a slash", mut: issuer("https://idp.example.com/?q=1"), wantField: "oidc"},
		{name: "issuer with a query and no path", mut: issuer("https://idp.example.com?x=1"), wantField: "oidc"},
		{name: "issuer with a fragment", mut: issuer("https://idp.example.com/#f"), wantField: "oidc"},
		{name: "unset client ID", mut: func(s *identity.ProviderSpec) { s.GetOidc().ClearClientId() }, wantField: "oidc"},
		{name: "empty client ID", mut: func(s *identity.ProviderSpec) { s.GetOidc().SetClientId("") }, wantField: "oidc"},
		{name: "client ID over 255 chars", mut: func(s *identity.ProviderSpec) {
			s.GetOidc().SetClientId(strings.Repeat("a", 256))
		}, wantField: "oidc"},
		{name: "client secret over 1024 chars", mut: func(s *identity.ProviderSpec) {
			s.GetOidc().SetClientSecret(strings.Repeat("a", 1025))
		}, wantField: "oidc"},
		{name: "21 scopes", mut: func(s *identity.ProviderSpec) {
			for range 21 {
				s.GetOidc().SetScopes(append(s.GetOidc().GetScopes(), "openid"))
			}
		}, wantField: "oidc"},
		{name: "an empty scope", mut: func(s *identity.ProviderSpec) { s.GetOidc().SetScopes([]string{"openid", ""}) }, wantField: "oidc"},
		{name: "a group from no claims", mut: func(s *identity.ProviderSpec) {
			s.GetOidc().SetGroupsFromClaims([]*identity.OIDCConnector_GroupFromClaims{group()})
		}, wantField: "oidc"},
		{name: "11 groups from claims", mut: func(s *identity.ProviderSpec) {
			for range 11 {
				s.GetOidc().SetGroupsFromClaims(append(s.GetOidc().GetGroupsFromClaims(), group("hd")))
			}
		}, wantField: "oidc"},
		{name: "51 role claims", mut: func(s *identity.ProviderSpec) {
			for range 51 {
				s.SetRoleClaims(append(s.GetRoleClaims(), claim("groups", "admins", identity.Role_ROLE_ADMIN)))
			}
		}, wantField: "role_claims"},
		{name: "claim on a claim Dex doesn't emit", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{claim("hd", "acme.com", identity.Role_ROLE_MEMBER)})
		}, wantField: "role_claims"},
		{name: "claim with unset name", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{identity.RoleClaim_builder{Value: new("v"), Role: identity.Role_ROLE_ADMIN.Enum()}.Build()})
		}, wantField: "role_claims"},
		{name: "claim with empty name", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{claim("", "v", identity.Role_ROLE_ADMIN)})
		}, wantField: "role_claims"},
		{name: "claim with unset value", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{identity.RoleClaim_builder{Name: new("groups"), Role: identity.Role_ROLE_ADMIN.Enum()}.Build()})
		}, wantField: "role_claims"},
		{name: "claim with empty value", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{claim("groups", "", identity.Role_ROLE_ADMIN)})
		}, wantField: "role_claims"},
		{name: "claim name over 255 chars", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{claim(strings.Repeat("a", 256), "v", identity.Role_ROLE_ADMIN)})
		}, wantField: "role_claims"},
		{name: "claim value over 255 chars", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{claim("groups", strings.Repeat("a", 256), identity.Role_ROLE_ADMIN)})
		}, wantField: "role_claims"},
		{name: "claim with unset role", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{identity.RoleClaim_builder{Name: new("groups"), Value: new("v")}.Build()})
		}, wantField: "role_claims"},
		{name: "unspecified claim role", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{claim("groups", "v", identity.Role_ROLE_UNSPECIFIED)})
		}, wantField: "role_claims"},
		{name: "undefined claim role", mut: func(s *identity.ProviderSpec) {
			s.SetRoleClaims([]*identity.RoleClaim{claim("groups", "v", identity.Role(99))})
		}, wantField: "role_claims"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := validSpec()
			tt.mut(s)
			requireViolationsOn(t, protovalidate.Validate(s), tt.wantField)
		})
	}
}

// TestRoleClaimNameRuleNamesDexClaims checks a role claim on a claim Dex
// doesn't emit fails the dedicated rule, so the error says what to use.
func TestRoleClaimNameRuleNamesDexClaims(t *testing.T) {
	t.Parallel()

	c := identity.RoleClaim_builder{Name: new("hd"), Value: new("acme.com"), Role: identity.Role_ROLE_MEMBER.Enum()}.Build()

	valErr, ok := errors.AsType[*protovalidate.ValidationError](protovalidate.Validate(c))
	require.True(t, ok)
	require.Len(t, valErr.Violations, 1)
	require.Equal(t, "role_claim.name.dex", valErr.Violations[0].Proto.GetRuleId())
}

// requireViolationsOn asserts that err is a protovalidate validation error
// whose violations are all on the given top-level field.
func requireViolationsOn(t *testing.T, err error, field string) {
	t.Helper()

	valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
	require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
	require.NotEmpty(t, valErr.Violations)

	for _, v := range valErr.Violations {
		elems := v.Proto.GetField().GetElements()
		require.NotEmpty(t, elems, "violation has no field path: %v", v.Proto)
		require.Equal(t, field, elems[0].GetFieldName(), "violation: %v", v.Proto)
	}
}
