package accounts_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
)

func TestDeleteRequestValidationAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.DeleteRequest
	}{
		{name: "letters only", req: &accounts.DeleteRequest{Id: "acmeco"}},
		{name: "letters and digits", req: &accounts.DeleteRequest{Id: "acct123"}},
		{name: "id at 5 chars", req: &accounts.DeleteRequest{Id: "abcde"}},
		{name: "id at 20 chars", req: &accounts.DeleteRequest{Id: strings.Repeat("a", 20)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, protovalidate.Validate(tt.req))
		})
	}
}

func TestDeleteRequestValidationRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *accounts.DeleteRequest
	}{
		{name: "empty id", req: &accounts.DeleteRequest{Id: ""}},
		{name: "id under 5 chars", req: &accounts.DeleteRequest{Id: "abcd"}},
		{name: "id over 20 chars", req: &accounts.DeleteRequest{Id: strings.Repeat("a", 21)}},
		{name: "id starts with a digit", req: &accounts.DeleteRequest{Id: "1acct"}},
		{name: "uppercase id", req: &accounts.DeleteRequest{Id: "Acct123"}},
		{name: "hyphen in id", req: &accounts.DeleteRequest{Id: "acct-123"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requireViolationsOn(t, protovalidate.Validate(tt.req), "id")
		})
	}
}
