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
		{name: "typical request", req: &accounts.UpdateRequest{Id: "acct123", Name: "Acme Corp"}},
		{name: "id at 5 chars", req: &accounts.UpdateRequest{Id: "abcde", Name: "Acme"}},
		{name: "id at 20 chars", req: &accounts.UpdateRequest{Id: strings.Repeat("a", 20), Name: "Acme"}},
		{name: "name at 2 chars", req: &accounts.UpdateRequest{Id: "acct123", Name: "ab"}},
		{
			name: "name at 100 chars",
			req:  &accounts.UpdateRequest{Id: "acct123", Name: strings.Repeat("a", 100)},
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
		{name: "empty id", req: &accounts.UpdateRequest{Id: "", Name: "Acme"}, wantField: "id"},
		{name: "id under 5 chars", req: &accounts.UpdateRequest{Id: "abcd", Name: "Acme"}, wantField: "id"},
		{
			name:      "id over 20 chars",
			req:       &accounts.UpdateRequest{Id: strings.Repeat("a", 21), Name: "Acme"},
			wantField: "id",
		},
		{name: "id starts with a digit", req: &accounts.UpdateRequest{Id: "1acct", Name: "Acme"}, wantField: "id"},
		{name: "uppercase id", req: &accounts.UpdateRequest{Id: "Acct123", Name: "Acme"}, wantField: "id"},
		{name: "hyphen in id", req: &accounts.UpdateRequest{Id: "acct-123", Name: "Acme"}, wantField: "id"},
		{name: "empty name", req: &accounts.UpdateRequest{Id: "acct123", Name: ""}, wantField: "name"},
		{name: "name under 2 chars", req: &accounts.UpdateRequest{Id: "acct123", Name: "a"}, wantField: "name"},
		{
			name:      "name over 100 chars",
			req:       &accounts.UpdateRequest{Id: "acct123", Name: strings.Repeat("a", 101)},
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
