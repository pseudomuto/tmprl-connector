package accounts_test

import (
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
)

func TestListRequestValidationAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.ListRequest
	}{
		{name: "an empty request", req: accounts.ListRequest_builder{}.Build()},
		{name: "page size 0 for the default", req: accounts.ListRequest_builder{PageSize: new(int32(0))}.Build()},
		{name: "page size 1", req: accounts.ListRequest_builder{PageSize: new(int32(1))}.Build()},
		{name: "page size 500", req: accounts.ListRequest_builder{PageSize: new(int32(500))}.Build()},
		{name: "deleted accounts and a token", req: accounts.ListRequest_builder{
			IncludeDeleted: new(true),
			PageToken:      new("abc"),
		}.Build()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req))
		})
	}
}

func TestListRequestValidationRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.ListRequest
	}{
		{name: "negative page size", req: accounts.ListRequest_builder{PageSize: new(int32(-1))}.Build()},
		{name: "page size over 500", req: accounts.ListRequest_builder{PageSize: new(int32(501))}.Build()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req), "page_size")
		})
	}
}
