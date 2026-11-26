package accounts_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// FuzzAccountIDRuleMatchesIdentity checks that the account_id proto rule and
// identity.ValidateAccountID accept exactly the same IDs, so requests and
// certificates can't disagree on what a valid account ID is. `go test` runs the
// seeds; `go test -fuzz` searches for inputs where the two disagree.
func FuzzAccountIDRuleMatchesIdentity(f *testing.F) {
	seeds := []string{
		"acmeco", "acct123", "abcde", strings.Repeat("a", 20),
		"", "abcd", strings.Repeat("a", 21), "1acct", "Acct123", "acct-123",
		"acct_123", "acmé12", "acmeco\n", " acmeco", "acme co",
	}
	for range 200 {
		seeds = append(seeds, identity.NewAccountID())
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, id string) {
		protoErr := protovalidate.Validate(accounts.DeleteRequest_builder{Id: new(id)}.Build())
		identityErr := identity.ValidateAccountID(id)

		require.Equal(t, identityErr == nil, protoErr == nil,
			"rules disagree on %q: proto: %v, identity: %v", id, protoErr, identityErr)
	})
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

func TestAccountIDRuleViolation(t *testing.T) {
	t.Parallel()

	err := protovalidate.Validate(accounts.DeleteRequest_builder{Id: new("acct-123")}.Build())

	valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
	require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
	require.Len(t, valErr.Violations, 1)
	require.Equal(t, "string.account_id", valErr.Violations[0].Proto.GetRuleId())
	require.Equal(t,
		"must be 5 to 20 lowercase letters and digits, starting with a letter",
		valErr.Violations[0].Proto.GetMessage(),
	)
}
