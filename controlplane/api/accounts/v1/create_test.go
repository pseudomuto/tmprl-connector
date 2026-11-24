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
		{name: "typical name", req: &accounts.CreateRequest{Name: "Acme Corp"}},
		{name: "name at 2 chars", req: &accounts.CreateRequest{Name: "ab"}},
		{name: "name at 100 chars", req: &accounts.CreateRequest{Name: strings.Repeat("a", 100)}},
		{
			name: "name length counts characters, not bytes",
			req:  &accounts.CreateRequest{Name: strings.Repeat("é", 100)},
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
		{name: "empty name", req: &accounts.CreateRequest{Name: ""}, wantField: "name"},
		{name: "name under 2 chars", req: &accounts.CreateRequest{Name: "a"}, wantField: "name"},
		{
			name:      "name over 100 chars",
			req:       &accounts.CreateRequest{Name: strings.Repeat("a", 101)},
			wantField: "name",
		},
		{
			name:      "multibyte name under 2 chars",
			req:       &accounts.CreateRequest{Name: "é"},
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
