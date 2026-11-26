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
		{name: "typical request", req: accounts.UpdateRequest_builder{Id: new("acct123"), Name: new("Acme Corp")}.Build()},
		{name: "id at 5 chars", req: accounts.UpdateRequest_builder{Id: new("abcde"), Name: new("Acme")}.Build()},
		{name: "id at 20 chars", req: accounts.UpdateRequest_builder{Id: new(strings.Repeat("a", 20)), Name: new("Acme")}.Build()},
		{name: "name at 2 chars", req: accounts.UpdateRequest_builder{Id: new("acct123"), Name: new("ab")}.Build()},
		{
			name: "name at 100 chars",
			req:  accounts.UpdateRequest_builder{Id: new("acct123"), Name: new(strings.Repeat("a", 100))}.Build(),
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
		{name: "unset id", req: accounts.UpdateRequest_builder{Name: new("Acme")}.Build(), wantField: "id"},
		{name: "empty id", req: accounts.UpdateRequest_builder{Id: new(""), Name: new("Acme")}.Build(), wantField: "id"},
		{name: "id under 5 chars", req: accounts.UpdateRequest_builder{Id: new("abcd"), Name: new("Acme")}.Build(), wantField: "id"},
		{
			name:      "id over 20 chars",
			req:       accounts.UpdateRequest_builder{Id: new(strings.Repeat("a", 21)), Name: new("Acme")}.Build(),
			wantField: "id",
		},
		{name: "id starts with a digit", req: accounts.UpdateRequest_builder{Id: new("1acct"), Name: new("Acme")}.Build(), wantField: "id"},
		{name: "uppercase id", req: accounts.UpdateRequest_builder{Id: new("Acct123"), Name: new("Acme")}.Build(), wantField: "id"},
		{name: "hyphen in id", req: accounts.UpdateRequest_builder{Id: new("acct-123"), Name: new("Acme")}.Build(), wantField: "id"},
		{name: "unset name", req: accounts.UpdateRequest_builder{Id: new("acct123")}.Build(), wantField: "name"},
		{name: "empty name", req: accounts.UpdateRequest_builder{Id: new("acct123"), Name: new("")}.Build(), wantField: "name"},
		{name: "name under 2 chars", req: accounts.UpdateRequest_builder{Id: new("acct123"), Name: new("a")}.Build(), wantField: "name"},
		{
			name:      "name over 100 chars",
			req:       accounts.UpdateRequest_builder{Id: new("acct123"), Name: new(strings.Repeat("a", 101))}.Build(),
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
