package identity_test

import (
	"fmt"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
)

const testID = 1

func TestUpdateProviderRequestValidation(t *testing.T) {
	t.Parallel()

	t.Run("a valid request is accepted", func(t *testing.T) {
		t.Parallel()

		req := identity.UpdateProviderRequest_builder{Id: proto.Int64(testID), Spec: validSpec()}.Build()
		require.NoError(t, protovalidate.Validate(req))
	})

	for _, id := range []int64{0, -1} {
		t.Run(fmt.Sprintf("id %d is rejected", id), func(t *testing.T) {
			t.Parallel()

			req := identity.UpdateProviderRequest_builder{Id: new(id), Spec: validSpec()}.Build()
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

		req := identity.UpdateProviderRequest_builder{Id: proto.Int64(testID)}.Build()
		requireViolationsOn(t, protovalidate.Validate(req), "spec")
	})
}

func TestProviderIDRequestsValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		req     proto.Message
		wantErr bool
	}{
		{name: "get accepts id 1", req: identity.GetProviderRequest_builder{Id: proto.Int64(1)}.Build()},
		{name: "get rejects an unset id", req: identity.GetProviderRequest_builder{}.Build(), wantErr: true},
		{name: "get rejects id 0", req: identity.GetProviderRequest_builder{Id: proto.Int64(0)}.Build(), wantErr: true},
		{name: "get rejects id -1", req: identity.GetProviderRequest_builder{Id: proto.Int64(-1)}.Build(), wantErr: true},
		{name: "delete accepts id 1", req: identity.DeleteProviderRequest_builder{Id: proto.Int64(1)}.Build()},
		{name: "delete rejects an unset id", req: identity.DeleteProviderRequest_builder{}.Build(), wantErr: true},
		{name: "delete rejects id 0", req: identity.DeleteProviderRequest_builder{Id: proto.Int64(0)}.Build(), wantErr: true},
		{name: "delete rejects id -1", req: identity.DeleteProviderRequest_builder{Id: proto.Int64(-1)}.Build(), wantErr: true},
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
