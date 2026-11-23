package controlplane_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
)

// Validation rules are tested next to the proto in controlplane/accounts/v1.
// These tests cover the handlers themselves.

func TestAccountsServiceStubsReturnUnimplemented(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		call func(context.Context, *controlplane.AccountsService) (any, error)
	}{
		{
			name: "create isn't implemented yet",
			call: func(ctx context.Context, svc *controlplane.AccountsService) (any, error) {
				return svc.Create(ctx, &accounts.CreateRequest{Name: "Acme Corp"})
			},
		},
		{
			name: "update isn't implemented yet",
			call: func(ctx context.Context, svc *controlplane.AccountsService) (any, error) {
				return svc.Update(ctx, &accounts.UpdateRequest{Id: "acct123", Name: "Acme Corp"})
			},
		},
		{
			name: "delete isn't implemented yet",
			call: func(ctx context.Context, svc *controlplane.AccountsService) (any, error) {
				return svc.Delete(ctx, &accounts.DeleteRequest{Id: "acct123"})
			},
		},
		{
			name: "undelete isn't implemented yet",
			call: func(ctx context.Context, svc *controlplane.AccountsService) (any, error) {
				return svc.Undelete(ctx, &accounts.UndeleteRequest{Id: "acct123"})
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp, err := tt.call(t.Context(), &controlplane.AccountsService{})

			require.Nil(t, resp)
			require.Equal(t, codes.Unimplemented, status.Code(err), "err: %v", err)
			// The stubs' own message, not the generated default, proves each
			// RPC has an explicit stub in AccountsService.
			require.Contains(t, status.Convert(err).Message(), "is not implemented yet")
		})
	}
}
