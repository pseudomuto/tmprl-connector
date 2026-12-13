package siteadmin_test

import (
	"errors"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
)

const (
	goodAccount = "acmeco"
	goodSite    = "prod-1"
)

func TestRequestsValidateAccountID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  func(accountID *string) proto.Message
	}{
		{"list sites", func(a *string) proto.Message {
			return siteadmin.ListSitesRequest_builder{AccountId: a}.Build()
		}},
		{"get site", func(a *string) proto.Message {
			return siteadmin.GetSiteRequest_builder{AccountId: a, Id: new(goodSite)}.Build()
		}},
		{"list site health events", func(a *string) proto.Message {
			return siteadmin.ListSiteHealthEventsRequest_builder{AccountId: a, SiteId: new(goodSite)}.Build()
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

		for _, bad := range []string{"", "Acme", "acct-123"} {
			t.Run(tt.name+" rejects account ID "+bad, func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(tt.req(new(bad))), "account_id")
			})
		}
	}
}

func TestRequestsValidateSiteID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		field string
		req   func(siteID *string) proto.Message
	}{
		{"get site", "id", func(s *string) proto.Message {
			return siteadmin.GetSiteRequest_builder{AccountId: new(goodAccount), Id: s}.Build()
		}},
		{"list site health events", "site_id", func(s *string) proto.Message {
			return siteadmin.ListSiteHealthEventsRequest_builder{AccountId: new(goodAccount), SiteId: s}.Build()
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name+" rejects an unset site ID", func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req(nil)), tt.field)
		})

		for _, bad := range []string{"", "Prod_1", "-prod"} {
			t.Run(tt.name+" rejects site ID "+bad, func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(tt.req(new(bad))), tt.field)
			})
		}
	}
}

func TestRequestsValidatePageSize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  func(size int32) proto.Message
	}{
		{"list site health events", func(n int32) proto.Message {
			return siteadmin.ListSiteHealthEventsRequest_builder{
				AccountId: new(goodAccount), SiteId: new(goodSite), PageSize: new(n),
			}.Build()
		}},
		{"list site health", func(n int32) proto.Message {
			return siteadmin.ListSiteHealthRequest_builder{PageSize: new(n)}.Build()
		}},
	}

	for _, tt := range tests {
		for _, n := range []int32{0, 500} {
			t.Run(tt.name+" accepts a page size in range", func(t *testing.T) {
				t.Parallel()

				require.NoError(t, protovalidate.Validate(tt.req(n)))
			})
		}
		for _, n := range []int32{-1, 501} {
			t.Run(tt.name+" rejects a page size out of range", func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(tt.req(n)), "page_size")
			})
		}
	}
}

func TestListSiteHealthRequestValidatesState(t *testing.T) {
	t.Parallel()

	t.Run("an unset state is every state", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, protovalidate.Validate(siteadmin.ListSiteHealthRequest_builder{}.Build()))
	})

	t.Run("a defined state is accepted", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, protovalidate.Validate(siteadmin.ListSiteHealthRequest_builder{
			State: sites.HealthState_HEALTH_STATE_UNHEALTHY.Enum(),
		}.Build()))
	})

	for name, state := range map[string]sites.HealthState{
		"an explicitly unspecified state is rejected": sites.HealthState_HEALTH_STATE_UNSPECIFIED,
		"an undefined state is rejected":              sites.HealthState(99),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(siteadmin.ListSiteHealthRequest_builder{
				State: state.Enum(),
			}.Build()), "state")
		})
	}
}

// requireViolationsOn checks that err is a validation error and that every
// violation is on field.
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
