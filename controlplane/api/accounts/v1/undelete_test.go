package accounts_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
)

func TestUndeleteRequestValidationAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.UndeleteRequest
	}{
		{name: "letters only", req: accounts.UndeleteRequest_builder{Id: new("acmeco")}.Build()},
		{name: "letters and digits", req: accounts.UndeleteRequest_builder{Id: new("acct123")}.Build()},
		{name: "id at 5 chars", req: accounts.UndeleteRequest_builder{Id: new("abcde")}.Build()},
		{name: "id at 20 chars", req: accounts.UndeleteRequest_builder{Id: new(strings.Repeat("a", 20))}.Build()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req))
		})
	}
}

func TestUndeleteRequestValidationRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.UndeleteRequest
	}{
		{name: "unset id", req: accounts.UndeleteRequest_builder{}.Build()},
		{name: "empty id", req: accounts.UndeleteRequest_builder{Id: new("")}.Build()},
		{name: "id under 5 chars", req: accounts.UndeleteRequest_builder{Id: new("abcd")}.Build()},
		{name: "id over 20 chars", req: accounts.UndeleteRequest_builder{Id: new(strings.Repeat("a", 21))}.Build()},
		{name: "id starts with a digit", req: accounts.UndeleteRequest_builder{Id: new("1acct")}.Build()},
		{name: "uppercase id", req: accounts.UndeleteRequest_builder{Id: new("Acct123")}.Build()},
		{name: "hyphen in id", req: accounts.UndeleteRequest_builder{Id: new("acct-123")}.Build()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req), "id")
		})
	}
}
