package serviceaccounts_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// FuzzServiceAccountNameRuleMatchesIdentity checks that the
// service_account_name proto rule and identity.ValidateServiceAccountName
// accept exactly the same names, so requests and certificates can't disagree
// on what a valid name is. `go test` runs the seeds; `go test -fuzz` searches
// for inputs where the two disagree.
func FuzzServiceAccountNameRuleMatchesIdentity(f *testing.F) {
	seeds := []string{
		"a", "ci", "tmprl-controller", "1ctl", strings.Repeat("a", 63),
		"", strings.Repeat("a", 64), "-ctl", "ctl-", "Ctl", "ctl_1", "ctl.1", "ns/ctl",
		"ctl\n", " ctl", "ctlé", strings.Repeat("é", 10),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, name string) {
		protoErr := protovalidate.Validate(serviceaccounts.IssueCertificateRequest_builder{Name: new(name), Csr: []byte("x")}.Build())
		identityErr := identity.ValidateServiceAccountName(name)

		require.Equal(t, identityErr == nil, protoErr == nil,
			"rules disagree on %q: proto: %v, identity: %v", name, protoErr, identityErr)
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
