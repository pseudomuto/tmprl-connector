package accounts_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
)

func TestUpdateRequestValidationAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.UpdateRequest
	}{
		{name: "typical request", req: accounts.UpdateRequest_builder{Id: "acct123", Name: "Acme Corp"}.Build()},
		{name: "id at 5 chars", req: accounts.UpdateRequest_builder{Id: "abcde", Name: "Acme"}.Build()},
		{name: "id at 20 chars", req: accounts.UpdateRequest_builder{Id: strings.Repeat("a", 20), Name: "Acme"}.Build()},
		{name: "name at 2 chars", req: accounts.UpdateRequest_builder{Id: "acct123", Name: "ab"}.Build()},
		{
			name: "name at 100 chars",
			req:  accounts.UpdateRequest_builder{Id: "acct123", Name: strings.Repeat("a", 100)}.Build(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req))
		})
	}
}

func TestUpdateRequestValidationRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		req       *accounts.UpdateRequest
		wantField string // top-level field every violation should be on
	}{
		{name: "empty id", req: accounts.UpdateRequest_builder{Id: "", Name: "Acme"}.Build(), wantField: "id"},
		{name: "id under 5 chars", req: accounts.UpdateRequest_builder{Id: "abcd", Name: "Acme"}.Build(), wantField: "id"},
		{
			name:      "id over 20 chars",
			req:       accounts.UpdateRequest_builder{Id: strings.Repeat("a", 21), Name: "Acme"}.Build(),
			wantField: "id",
		},
		{name: "id starts with a digit", req: accounts.UpdateRequest_builder{Id: "1acct", Name: "Acme"}.Build(), wantField: "id"},
		{name: "uppercase id", req: accounts.UpdateRequest_builder{Id: "Acct123", Name: "Acme"}.Build(), wantField: "id"},
		{name: "hyphen in id", req: accounts.UpdateRequest_builder{Id: "acct-123", Name: "Acme"}.Build(), wantField: "id"},
		{name: "empty name", req: accounts.UpdateRequest_builder{Id: "acct123", Name: ""}.Build(), wantField: "name"},
		{name: "name under 2 chars", req: accounts.UpdateRequest_builder{Id: "acct123", Name: "a"}.Build(), wantField: "name"},
		{
			name:      "name over 100 chars",
			req:       accounts.UpdateRequest_builder{Id: "acct123", Name: strings.Repeat("a", 101)}.Build(),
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
