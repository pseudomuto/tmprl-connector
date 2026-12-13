package sites_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// FuzzSiteIDRuleMatchesIdentity checks that the site_id proto rule and
// identity.ValidateSiteID accept exactly the same IDs, so requests and
// certificates can't disagree on what a valid site ID is. `go test` runs the
// seeds; `go test -fuzz` searches for inputs where the two disagree.
func FuzzSiteIDRuleMatchesIdentity(f *testing.F) {
	seeds := []string{
		"a", "ci", "edge-1", "1edge", strings.Repeat("a", 63),
		"", strings.Repeat("a", 64), "-edge", "edge-", "Edge", "edge_1", "edge.1", "ns/edge",
		"edge\n", " edge", "edgé", strings.Repeat("é", 10),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, id string) {
		protoErr := protovalidate.Validate(sites.GetSiteRequest_builder{Id: new(id)}.Build())
		identityErr := identity.ValidateSiteID(id)

		require.Equal(t, identityErr == nil, protoErr == nil,
			"rules disagree on %q: proto: %v, identity: %v", id, protoErr, identityErr)
	})
}

func TestSiteIDIsRequired(t *testing.T) {
	t.Parallel()

	csr := []byte("csr")
	requests := []struct {
		name  string
		field string
		build func(id *string) proto.Message
	}{
		{name: "CreateSiteRequest", field: "id", build: func(id *string) proto.Message {
			return sites.CreateSiteRequest_builder{Id: id}.Build()
		}},
		{name: "GetSiteRequest", field: "id", build: func(id *string) proto.Message {
			return sites.GetSiteRequest_builder{Id: id}.Build()
		}},
		{name: "UpdateSiteRequest", field: "id", build: func(id *string) proto.Message {
			return sites.UpdateSiteRequest_builder{Id: id, Description: new("")}.Build()
		}},
		{name: "DeleteSiteRequest", field: "id", build: func(id *string) proto.Message {
			return sites.DeleteSiteRequest_builder{Id: id}.Build()
		}},
		{name: "IssueCertificateRequest", field: "site_id", build: func(id *string) proto.Message {
			return sites.IssueCertificateRequest_builder{SiteId: id, Csr: csr}.Build()
		}},
	}
	ids := []struct {
		name string
		id   *string
	}{
		{name: "unset", id: nil},
		{name: "empty", id: new("")},
		{name: "a dot", id: new("edge.1")},
		{name: "uppercase", id: new("Edge")},
		{name: "64 chars", id: new(strings.Repeat("a", 64))},
	}

	for _, req := range requests {
		t.Run(req.name+" accepts a valid ID", func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(req.build(new("edge-1"))))
		})

		for _, tt := range ids {
			t.Run(req.name+" rejects an ID that is "+tt.name, func(t *testing.T) {
				t.Parallel()

				requireViolationsOn(t, protovalidate.Validate(req.build(tt.id)), req.field)
			})
		}
	}
}

func TestDescription(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		msg     proto.Message
		wantErr bool
	}{
		{
			name: "a create request takes 256 chars",
			msg:  sites.CreateSiteRequest_builder{Id: new("edge-1"), Description: new(strings.Repeat("a", 256))}.Build(),
		},
		{
			name:    "a create request rejects 257 chars",
			msg:     sites.CreateSiteRequest_builder{Id: new("edge-1"), Description: new(strings.Repeat("a", 257))}.Build(),
			wantErr: true,
		},
		{
			name: "a create request doesn't need one",
			msg:  sites.CreateSiteRequest_builder{Id: new("edge-1")}.Build(),
		},
		{
			name:    "an update request needs one",
			msg:     sites.UpdateSiteRequest_builder{Id: new("edge-1")}.Build(),
			wantErr: true,
		},
		{
			name: "an update request takes an empty one, which clears it",
			msg:  sites.UpdateSiteRequest_builder{Id: new("edge-1"), Description: new("")}.Build(),
		},
		{
			name:    "an update request rejects 257 chars",
			msg:     sites.UpdateSiteRequest_builder{Id: new("edge-1"), Description: new(strings.Repeat("a", 257))}.Build(),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.msg)
			if tt.wantErr {
				requireViolationsOn(t, err, "description")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestIssueCertificateCSR(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		csr  []byte
	}{
		{name: "unset", csr: nil},
		{name: "empty", csr: []byte{}},
		{name: "over 16384 bytes", csr: make([]byte, 16385)},
	}

	for _, tt := range tests {
		t.Run("rejects a CSR that is "+tt.name, func(t *testing.T) {
			t.Parallel()

			msg := sites.IssueCertificateRequest_builder{SiteId: new("edge-1"), Csr: tt.csr}.Build()
			requireViolationsOn(t, protovalidate.Validate(msg), "csr")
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

func TestListSiteHealthEventsRequestValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		req     *sites.ListSiteHealthEventsRequest
		wantErr bool
	}{
		{name: "a site ID", req: sites.ListSiteHealthEventsRequest_builder{SiteId: new("edge-1")}.Build()},
		{name: "no site ID", req: sites.ListSiteHealthEventsRequest_builder{}.Build(), wantErr: true},
		{name: "an empty site ID", req: sites.ListSiteHealthEventsRequest_builder{SiteId: new("")}.Build(), wantErr: true},
		{name: "a page size of 500",
			req: sites.ListSiteHealthEventsRequest_builder{SiteId: new("edge-1"), PageSize: new(int32(500))}.Build()},
		{name: "a page size of 501",
			req:     sites.ListSiteHealthEventsRequest_builder{SiteId: new("edge-1"), PageSize: new(int32(501))}.Build(),
			wantErr: true},
		{name: "a negative page size",
			req:     sites.ListSiteHealthEventsRequest_builder{SiteId: new("edge-1"), PageSize: new(int32(-1))}.Build(),
			wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.req)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
