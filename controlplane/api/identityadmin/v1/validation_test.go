package identityadmin_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
)

const (
	goodAccount = "acmeco"
	testID      = "acmeco.abc"
)

func spec() *identity.ProviderSpec {
	return identity.ProviderSpec_builder{
		Name: new("Acme SSO"),
		Oidc: identity.OIDCConnector_builder{Issuer: new("https://idp.example.com"), ClientId: new("tmprl")}.Build(),
	}.Build()
}

func TestRequestsValidateAccountID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  func(accountID *string) proto.Message
	}{
		{"create", func(a *string) proto.Message {
			return identityadmin.CreateProviderRequest_builder{AccountId: a, Spec: spec()}.Build()
		}},
		{"get", func(a *string) proto.Message {
			return identityadmin.GetProviderRequest_builder{AccountId: a, Id: new(testID)}.Build()
		}},
		{"list", func(a *string) proto.Message {
			return identityadmin.ListProvidersRequest_builder{AccountId: a}.Build()
		}},
		{"update", func(a *string) proto.Message {
			return identityadmin.UpdateProviderRequest_builder{AccountId: a, Id: new(testID), Spec: spec()}.Build()
		}},
		{"delete", func(a *string) proto.Message {
			return identityadmin.DeleteProviderRequest_builder{AccountId: a, Id: new(testID)}.Build()
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name+" accepts a valid account ID", func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req(new(goodAccount))))
		})

		t.Run(tt.name+" rejects an unset account ID", func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req(nil)), "account_id")
		})

		for _, bad := range []string{"", "Acct123", "acct-123", "abcd", "1acctt"} {
			t.Run(tt.name+" rejects account ID "+bad, func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(tt.req(new(bad))), "account_id")
			})
		}
	}
}

func TestRequestsValidateProviderFields(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 129)
	badSpec := spec()
	badSpec.GetOidc().SetIssuer("http://idp.example.com")

	tests := []struct {
		name      string
		req       proto.Message
		wantField string
	}{
		{"create without a spec", identityadmin.CreateProviderRequest_builder{AccountId: new(goodAccount)}.Build(), "spec"},
		{"create with an invalid spec", identityadmin.CreateProviderRequest_builder{AccountId: new(goodAccount), Spec: badSpec}.Build(), "spec"},
		{"get without an id", identityadmin.GetProviderRequest_builder{AccountId: new(goodAccount)}.Build(), "id"},
		{"get with an empty id", identityadmin.GetProviderRequest_builder{AccountId: new(goodAccount), Id: new("")}.Build(), "id"},
		{"get with an id over 128 chars", identityadmin.GetProviderRequest_builder{AccountId: new(goodAccount), Id: new(long)}.Build(), "id"},
		{"update without an id", identityadmin.UpdateProviderRequest_builder{AccountId: new(goodAccount), Spec: spec()}.Build(), "id"},
		{"update with an empty id", identityadmin.UpdateProviderRequest_builder{AccountId: new(goodAccount), Id: new(""), Spec: spec()}.Build(), "id"},
		{"update with an id over 128 chars", identityadmin.UpdateProviderRequest_builder{AccountId: new(goodAccount), Id: new(long), Spec: spec()}.Build(), "id"},
		{"update without a spec", identityadmin.UpdateProviderRequest_builder{AccountId: new(goodAccount), Id: new(testID)}.Build(), "spec"},
		{"delete without an id", identityadmin.DeleteProviderRequest_builder{AccountId: new(goodAccount)}.Build(), "id"},
		{"delete with an empty id", identityadmin.DeleteProviderRequest_builder{AccountId: new(goodAccount), Id: new("")}.Build(), "id"},
		{"delete with an id over 128 chars", identityadmin.DeleteProviderRequest_builder{AccountId: new(goodAccount), Id: new(long)}.Build(), "id"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req), tt.wantField)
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
