package identity_test

import (
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
)

func TestCreateProviderRequestValidation(t *testing.T) {
	t.Parallel()

	t.Run("a valid spec is accepted", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, protovalidate.Validate(identity.CreateProviderRequest_builder{Spec: validSpec()}.Build()))
	})

	t.Run("a missing spec is rejected", func(t *testing.T) {
		t.Parallel()

		requireViolationsOn(t, protovalidate.Validate(identity.CreateProviderRequest_builder{}.Build()), "spec")
	})

	t.Run("an invalid spec is rejected", func(t *testing.T) {
		t.Parallel()

		spec := validSpec()
		spec.GetOidc().SetIssuer("http://idp.example.com")
		requireViolationsOn(t, protovalidate.Validate(identity.CreateProviderRequest_builder{Spec: spec}.Build()), "spec")
	})
}
