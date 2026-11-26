package accounts_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
)

func TestCreateRequestValidationAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.CreateRequest
	}{
		{name: "typical name", req: accounts.CreateRequest_builder{Name: new("Acme Corp")}.Build()},
		{name: "name at 2 chars", req: accounts.CreateRequest_builder{Name: new("ab")}.Build()},
		{name: "name at 100 chars", req: accounts.CreateRequest_builder{Name: new(strings.Repeat("a", 100))}.Build()},
		{
			name: "name length counts characters, not bytes",
			req:  accounts.CreateRequest_builder{Name: new(strings.Repeat("é", 100))}.Build(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req))
		})
	}
}

func TestCreateRequestValidationRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		req       *accounts.CreateRequest
		wantField string // top-level field every violation should be on
	}{
		{name: "unset name", req: accounts.CreateRequest_builder{}.Build(), wantField: "name"},
		{name: "empty name", req: accounts.CreateRequest_builder{Name: new("")}.Build(), wantField: "name"},
		{name: "name under 2 chars", req: accounts.CreateRequest_builder{Name: new("a")}.Build(), wantField: "name"},
		{
			name:      "name over 100 chars",
			req:       accounts.CreateRequest_builder{Name: new(strings.Repeat("a", 101))}.Build(),
			wantField: "name",
		},
		{
			name:      "multibyte name under 2 chars",
			req:       accounts.CreateRequest_builder{Name: new("é")}.Build(),
			wantField: "name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req), tt.wantField)
		})
	}
}
