package api_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// Validation rules are tested next to the proto in controlplane/accounts/v1,
// and the store's semantics in store. These tests cover the handlers: that
// they reach the store and map its errors to the right codes.

func TestAccountsServiceManagesAccounts(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	created, err := client.Create(ctx, accounts.CreateRequest_builder{Name: new("Acme")}.Build())
	require.NoError(t, err)
	acct := created.GetAccount()
	require.NoError(t, identity.ValidateAccountID(acct.GetId()))
	require.Equal(t, "Acme", acct.GetName())
	require.NotNil(t, acct.GetCreatedAt())
	require.NotNil(t, acct.GetUpdatedAt())
	require.Nil(t, acct.GetDeletedAt())

	updated, err := client.Update(ctx, accounts.UpdateRequest_builder{Id: new(acct.GetId()), Name: new("Acme Corp")}.Build())
	require.NoError(t, err)
	require.Equal(t, "Acme Corp", updated.GetAccount().GetName())

	deleted, err := client.Delete(ctx, accounts.DeleteRequest_builder{Id: new(acct.GetId())}.Build())
	require.NoError(t, err)
	require.NotNil(t, deleted.GetAccount().GetDeletedAt())

	_, err = client.Update(ctx, accounts.UpdateRequest_builder{Id: new(acct.GetId()), Name: new("Too Late")}.Build())
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "updating a deleted account: %v", err)

	restored, err := client.Undelete(ctx, accounts.UndeleteRequest_builder{Id: new(acct.GetId())}.Build())
	require.NoError(t, err)
	require.Nil(t, restored.GetAccount().GetDeletedAt())
	require.Equal(t, "Acme Corp", restored.GetAccount().GetName())
}

func TestAccountsServiceReportsUnknownAccounts(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, issuers.GlobalAdmin(t))

	const unknown = "nosuchacct"
	tests := []struct {
		name string
		call func() error
	}{
		{
			name: "update",
			call: func() error {
				_, err := client.Update(ctx, accounts.UpdateRequest_builder{Id: proto.String(unknown), Name: new("Nope")}.Build())
				return err
			},
		},
		{
			name: "delete",
			call: func() error {
				_, err := client.Delete(ctx, accounts.DeleteRequest_builder{Id: proto.String(unknown)}.Build())
				return err
			},
		},
		{
			name: "undelete",
			call: func() error {
				_, err := client.Undelete(ctx, accounts.UndeleteRequest_builder{Id: proto.String(unknown)}.Build())
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name+" of an unknown account isn't found", func(t *testing.T) {
			t.Parallel()

			err := tt.call()
			require.Equal(t, codes.NotFound, status.Code(err), "err: %v", err)
		})
	}
}

func TestAccountsServiceHidesStoreFailures(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	cfg := config(t, env, issuers)
	addr := startServer(t, cfg)
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))

	cfg.Store.Close() // every query now fails

	_, err := client.Create(servertest.TokenContext(t, issuers.GlobalAdmin(t)), accounts.CreateRequest_builder{Name: new("Acme")}.Build())
	require.Equal(t, codes.Internal, status.Code(err), "err: %v", err)
	require.Equal(t, "creating account failed", status.Convert(err).Message(), "the cause stays in the logs")
}

func TestAccountsServiceRefusesToDeleteThePlatformAccount(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	addr := startServer(t, config(t, env, issuers))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))

	_, err := client.Delete(servertest.TokenContext(t, issuers.GlobalAdmin(t)),
		accounts.DeleteRequest_builder{Id: proto.String(identity.PlatformAccountID)}.Build())

	require.Equal(t, codes.FailedPrecondition, status.Code(err), "err: %v", err)
}
