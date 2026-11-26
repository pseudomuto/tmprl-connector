package identityadmin_test

import (
	"errors"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
)

const (
	goodAccount = "acmeco"
	testID      = 1
)

func spec() *identity.Provider_Spec {
	return &identity.Provider_Spec{Issuer: "https://idp.example.com", Audience: "tmprl"}
}

func TestRequestsValidateAccountID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  func(accountID string) proto.Message
	}{
		{"create", func(a string) proto.Message {
			return &identityadmin.CreateProviderRequest{AccountId: a, Spec: spec()}
		}},
		{"get", func(a string) proto.Message {
			return &identityadmin.GetProviderRequest{AccountId: a, Id: testID}
		}},
		{"list", func(a string) proto.Message {
			return &identityadmin.ListProvidersRequest{AccountId: a}
		}},
		{"update", func(a string) proto.Message {
			return &identityadmin.UpdateProviderRequest{AccountId: a, Id: testID, Spec: spec()}
		}},
		{"delete", func(a string) proto.Message {
			return &identityadmin.DeleteProviderRequest{AccountId: a, Id: testID}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name+" accepts a valid account ID", func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req(goodAccount)))
		})

		for _, bad := range []string{"", "Acct123", "acct-123", "abcd", "1acctt"} {
			t.Run(tt.name+" rejects account ID "+bad, func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(tt.req(bad)), "account_id")
			})
		}
	}
}

func TestRequestsValidateProviderFields(t *testing.T) {
	t.Parallel()

	badSpec := spec()
	badSpec.Issuer = "http://idp.example.com"

	tests := []struct {
		name      string
		req       proto.Message
		wantField string
	}{
		{"create without a spec", &identityadmin.CreateProviderRequest{AccountId: goodAccount}, "spec"},
		{"create with an invalid spec", &identityadmin.CreateProviderRequest{AccountId: goodAccount, Spec: badSpec}, "spec"},
		{"get with id 0", &identityadmin.GetProviderRequest{AccountId: goodAccount}, "id"},
		{"get with id -1", &identityadmin.GetProviderRequest{AccountId: goodAccount, Id: -1}, "id"},
		{"update with id 0", &identityadmin.UpdateProviderRequest{AccountId: goodAccount, Spec: spec()}, "id"},
		{"update with id -1", &identityadmin.UpdateProviderRequest{AccountId: goodAccount, Id: -1, Spec: spec()}, "id"},
		{"update without a spec", &identityadmin.UpdateProviderRequest{AccountId: goodAccount, Id: testID}, "spec"},
		{"delete with id 0", &identityadmin.DeleteProviderRequest{AccountId: goodAccount}, "id"},
		{"delete with id -1", &identityadmin.DeleteProviderRequest{AccountId: goodAccount, Id: -1}, "id"},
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
