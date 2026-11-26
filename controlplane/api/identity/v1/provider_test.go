package identity_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
)

func validSpec() *identity.Provider_Spec {
	return &identity.Provider_Spec{
		Issuer:   "https://idp.example.com",
		Audience: "tmprl",
	}
}

func TestProviderSpecValidationAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		mut  func(s *identity.Provider_Spec)
	}{
		{name: "minimal spec", mut: func(*identity.Provider_Spec) {}},
		{name: "issuer with a path", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://idp.example.com/tenant/1" }},
		{name: "issuer with an Okta-style path", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://idp.example.com/oauth2/default" }},
		{name: "issuer with a tenant and version path", mut: func(s *identity.Provider_Spec) {
			s.Issuer = "https://login.microsoftonline.com/0f4e2a1c-1111-2222-3333-444455556666/v2.0"
		}},
		{name: "audience at 255 chars", mut: func(s *identity.Provider_Spec) { s.Audience = strings.Repeat("a", 255) }},
		{name: "no role claims without requiring one", mut: func(s *identity.Provider_Spec) {
			s.RequireRoleClaim = false
			s.RoleClaims = nil
		}},
		{name: "50 role claims", mut: func(s *identity.Provider_Spec) {
			for range 50 {
				s.RoleClaims = append(s.RoleClaims, &identity.RoleClaim{
					Name: "groups", Value: "admins", Role: identity.Role_ROLE_ADMIN,
				})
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
		return &identity.RoleClaim{Name: name, Value: value, Role: role}
	}

	tests := []struct {
		name      string
		mut       func(s *identity.Provider_Spec)
		wantField string
	}{
		{name: "empty issuer", mut: func(s *identity.Provider_Spec) { s.Issuer = "" }, wantField: "issuer"},
		{name: "http issuer", mut: func(s *identity.Provider_Spec) { s.Issuer = "http://idp.example.com" }, wantField: "issuer"},
		{name: "issuer with no host", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://" }, wantField: "issuer"},
		{name: "issuer that is not a URI", mut: func(s *identity.Provider_Spec) { s.Issuer = "not a uri" }, wantField: "issuer"},
		{name: "issuer over 2048 chars", mut: func(s *identity.Provider_Spec) {
			s.Issuer = "https://idp.example.com/" + strings.Repeat("a", 2048)
		}, wantField: "issuer"},
		{name: "issuer with user info", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://user@idp.example.com" }, wantField: "issuer"},
		{name: "issuer with user info and password", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://user:pw@idp.example.com" }, wantField: "issuer"},
		{name: "issuer with a query after a slash", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://idp.example.com/?q=1" }, wantField: "issuer"},
		{name: "issuer with a query and no path", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://idp.example.com?x=1" }, wantField: "issuer"},
		{name: "issuer with a fragment", mut: func(s *identity.Provider_Spec) { s.Issuer = "https://idp.example.com/#f" }, wantField: "issuer"},
		{name: "empty audience", mut: func(s *identity.Provider_Spec) { s.Audience = "" }, wantField: "audience"},
		{name: "audience over 255 chars", mut: func(s *identity.Provider_Spec) {
			s.Audience = strings.Repeat("a", 256)
		}, wantField: "audience"},
		{name: "51 role claims", mut: func(s *identity.Provider_Spec) {
			for range 51 {
				s.RoleClaims = append(s.RoleClaims, claim("groups", "admins", identity.Role_ROLE_ADMIN))
			}
		}, wantField: "role_claims"},
		{name: "claim with empty name", mut: func(s *identity.Provider_Spec) {
			s.RoleClaims = []*identity.RoleClaim{claim("", "v", identity.Role_ROLE_ADMIN)}
		}, wantField: "role_claims"},
		{name: "claim with empty value", mut: func(s *identity.Provider_Spec) {
			s.RoleClaims = []*identity.RoleClaim{claim("n", "", identity.Role_ROLE_ADMIN)}
		}, wantField: "role_claims"},
		{name: "claim name over 255 chars", mut: func(s *identity.Provider_Spec) {
			s.RoleClaims = []*identity.RoleClaim{claim(strings.Repeat("a", 256), "v", identity.Role_ROLE_ADMIN)}
		}, wantField: "role_claims"},
		{name: "claim value over 255 chars", mut: func(s *identity.Provider_Spec) {
			s.RoleClaims = []*identity.RoleClaim{claim("n", strings.Repeat("a", 256), identity.Role_ROLE_ADMIN)}
		}, wantField: "role_claims"},
		{name: "unspecified claim role", mut: func(s *identity.Provider_Spec) {
			s.RoleClaims = []*identity.RoleClaim{claim("n", "v", identity.Role_ROLE_UNSPECIFIED)}
		}, wantField: "role_claims"},
		{name: "undefined claim role", mut: func(s *identity.Provider_Spec) {
			s.RoleClaims = []*identity.RoleClaim{claim("n", "v", identity.Role(99))}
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
