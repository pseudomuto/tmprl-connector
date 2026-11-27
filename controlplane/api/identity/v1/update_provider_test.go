package identity_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
)

const testID = "acmeco.abc"

func TestUpdateProviderRequestValidation(t *testing.T) {
	t.Parallel()

	t.Run("a valid request is accepted", func(t *testing.T) {
		t.Parallel()

		req := identity.UpdateProviderRequest_builder{Id: new(testID), Spec: validSpec()}.Build()
		require.NoError(t, protovalidate.Validate(req))
	})

	for _, tt := range []struct{ name, id string }{
		{name: "an empty id is rejected", id: ""},
		{name: "an id over 128 chars is rejected", id: strings.Repeat("a", 129)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := identity.UpdateProviderRequest_builder{Id: new(tt.id), Spec: validSpec()}.Build()
			requireViolationsOn(t, protovalidate.Validate(req), "id")
		})
	}

	t.Run("an unset id is rejected", func(t *testing.T) {
		t.Parallel()

		req := identity.UpdateProviderRequest_builder{Spec: validSpec()}.Build()
		requireViolationsOn(t, protovalidate.Validate(req), "id")
	})

	t.Run("a missing spec is rejected", func(t *testing.T) {
		t.Parallel()

		req := identity.UpdateProviderRequest_builder{Id: new(testID)}.Build()
		requireViolationsOn(t, protovalidate.Validate(req), "spec")
	})
}

func TestProviderIDRequestsValidation(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 129)

	tests := []struct {
		name    string
		req     proto.Message
		wantErr bool
	}{
		{name: "get accepts a connector id", req: identity.GetProviderRequest_builder{Id: new(testID)}.Build()},
		{name: "get rejects an unset id", req: identity.GetProviderRequest_builder{}.Build(), wantErr: true},
		{name: "get rejects an empty id", req: identity.GetProviderRequest_builder{Id: new("")}.Build(), wantErr: true},
		{name: "get rejects an id over 128 chars", req: identity.GetProviderRequest_builder{Id: new(long)}.Build(), wantErr: true},
		{name: "delete accepts a connector id", req: identity.DeleteProviderRequest_builder{Id: new(testID)}.Build()},
		{name: "delete rejects an unset id", req: identity.DeleteProviderRequest_builder{}.Build(), wantErr: true},
		{name: "delete rejects an empty id", req: identity.DeleteProviderRequest_builder{Id: new("")}.Build(), wantErr: true},
		{name: "delete rejects an id over 128 chars", req: identity.DeleteProviderRequest_builder{Id: new(long)}.Build(), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.req)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			requireViolationsOn(t, err, "id")
		})
	}
}
