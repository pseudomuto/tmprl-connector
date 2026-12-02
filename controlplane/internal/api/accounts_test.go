package api_test

import (
	"context"
	"encoding/base64"
	"slices"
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
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, broker.GlobalAdmin(t))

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
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, broker.GlobalAdmin(t))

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
	broker := servertest.NewBroker(t)
	cfg := config(t, env, broker)
	addr := startServer(t, cfg)
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))

	cfg.Store.Close() // every query now fails

	_, err := client.Create(servertest.TokenContext(t, broker.GlobalAdmin(t)), accounts.CreateRequest_builder{Name: new("Acme")}.Build())
	require.Equal(t, codes.Internal, status.Code(err), "err: %v", err)
	require.Equal(t, "creating account failed", status.Convert(err).Message(), "the cause stays in the logs")
}

func TestAccountsServiceRefusesToDeleteThePlatformAccount(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))

	_, err := client.Delete(servertest.TokenContext(t, broker.GlobalAdmin(t)),
		accounts.DeleteRequest_builder{Id: proto.String(identity.PlatformAccountID)}.Build())

	require.Equal(t, codes.FailedPrecondition, status.Code(err), "err: %v", err)
}

func TestAccountsServiceGetsAccounts(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
	ctx := servertest.TokenContext(t, broker.GlobalAdmin(t))

	t.Run("Get returns a deleted account with deletedAt set", func(t *testing.T) {
		t.Parallel()

		created, err := client.Create(ctx, accounts.CreateRequest_builder{Name: new("Gone")}.Build())
		require.NoError(t, err)
		id := created.GetAccount().GetId()

		got, err := client.Get(ctx, accounts.GetRequest_builder{Id: new(id)}.Build())
		require.NoError(t, err)
		require.Equal(t, "Gone", got.GetAccount().GetName())
		require.Nil(t, got.GetAccount().GetDeletedAt())

		_, err = client.Delete(ctx, accounts.DeleteRequest_builder{Id: new(id)}.Build())
		require.NoError(t, err)

		got, err = client.Get(ctx, accounts.GetRequest_builder{Id: new(id)}.Build())
		require.NoError(t, err)
		require.NotNil(t, got.GetAccount().GetDeletedAt())
	})

	t.Run("Get of an unknown account is NotFound", func(t *testing.T) {
		t.Parallel()

		_, err := client.Get(ctx, accounts.GetRequest_builder{Id: new("nosuchacct")}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "err: %v", err)
	})
}

func TestAccountsServiceListsAccounts(t *testing.T) {
	t.Parallel()

	// listAll pages through every account, returning their IDs and the
	// tokens the server handed out along the way.
	listAll := func(
		t *testing.T,
		client accounts.AccountsServiceClient,
		ctx context.Context,
		size int32,
		includeDeleted bool,
	) (ids, tokens []string) {
		t.Helper()

		token := ""
		for range 100 {
			resp, err := client.List(ctx, accounts.ListRequest_builder{
				PageSize:       new(size),
				PageToken:      new(token),
				IncludeDeleted: new(includeDeleted),
			}.Build())
			require.NoError(t, err)

			for _, a := range resp.GetAccounts() {
				ids = append(ids, a.GetId())
			}

			token = resp.GetNextPageToken()
			if token == "" {
				return ids, tokens
			}
			tokens = append(tokens, token)
		}

		require.FailNow(t, "paging never ended")
		return nil, nil
	}

	newClient := func(t *testing.T) (accounts.AccountsServiceClient, context.Context) {
		t.Helper()

		env := servertest.NewEnv(t)
		broker := servertest.NewBroker(t)
		addr := startServer(t, config(t, env, broker))

		return accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil))),
			servertest.TokenContext(t, broker.GlobalAdmin(t))
	}

	// create adds n accounts to the ones the env starts with, returning the
	// new IDs.
	create := func(t *testing.T, client accounts.AccountsServiceClient, ctx context.Context, n int) []string {
		t.Helper()

		var ids []string
		for range n {
			resp, err := client.Create(ctx, accounts.CreateRequest_builder{Name: new("Acme")}.Build())
			require.NoError(t, err)
			ids = append(ids, resp.GetAccount().GetId())
		}

		return ids
	}

	t.Run("List pages through every account", func(t *testing.T) {
		t.Parallel()

		client, ctx := newClient(t)
		seeded, _ := listAll(t, client, ctx, 100, false)
		require.Contains(t, seeded, identity.PlatformAccountID)

		// Top up to 5 accounts, so 2 a page is 3 pages.
		want := append(seeded, create(t, client, ctx, 5-len(seeded))...)
		slices.Sort(want)

		ids, tokens := listAll(t, client, ctx, 2, false)
		require.Equal(t, want, ids)
		require.Len(t, tokens, 2)
		require.Equal(t, base64.RawURLEncoding.EncodeToString([]byte(want[1])), tokens[0])
		require.Equal(t, base64.RawURLEncoding.EncodeToString([]byte(want[3])), tokens[1])
	})

	t.Run("a full last page has no next token", func(t *testing.T) {
		t.Parallel()

		client, ctx := newClient(t)
		seeded, _ := listAll(t, client, ctx, 100, false)
		create(t, client, ctx, 4-len(seeded)) // 4 accounts = 2 * page size

		ids, tokens := listAll(t, client, ctx, 2, false)
		require.Len(t, ids, 4)
		require.Len(t, tokens, 1, "no empty trailing page")
	})

	t.Run("List includes deleted accounts only when asked", func(t *testing.T) {
		t.Parallel()

		client, ctx := newClient(t)
		seeded, _ := listAll(t, client, ctx, 100, false)
		created := create(t, client, ctx, 2)
		_, err := client.Delete(ctx, accounts.DeleteRequest_builder{Id: new(created[0])}.Build())
		require.NoError(t, err)

		ids, _ := listAll(t, client, ctx, 10, false)
		require.Len(t, ids, len(seeded)+1)
		require.NotContains(t, ids, created[0])

		ids, _ = listAll(t, client, ctx, 10, true)
		require.Len(t, ids, len(seeded)+2)
		require.Contains(t, ids, created[0])
	})

	t.Run("the default page size applies when none is given", func(t *testing.T) {
		t.Parallel()

		client, ctx := newClient(t)
		seeded, _ := listAll(t, client, ctx, 100, false)
		create(t, client, ctx, 2)

		resp, err := client.List(ctx, accounts.ListRequest_builder{}.Build())
		require.NoError(t, err)
		require.Len(t, resp.GetAccounts(), len(seeded)+2)
		require.Empty(t, resp.GetNextPageToken())
	})

	t.Run("a tampered page token is InvalidArgument", func(t *testing.T) {
		t.Parallel()

		client, ctx := newClient(t)

		for name, token := range map[string]string{
			"not base64":        "!!!",
			"not an account ID": base64.RawURLEncoding.EncodeToString([]byte("Bad ID")),
		} {
			_, err := client.List(ctx, accounts.ListRequest_builder{PageToken: new(token)}.Build())
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%s: %v", name, err)
			require.Equal(t, "invalid page token", status.Convert(err).Message(), name)
		}
	})
}

func TestAccountsServiceReadsAreAdminOnly(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	addr := startServer(t, config(t, env, broker))
	client := accounts.NewAccountsServiceClient(servertest.Dial(t, addr, env.ClientTLS(nil)))

	tests := []struct {
		name  string
		token string
	}{
		{name: "account users", token: broker.AccountUser(t)},
		{name: "account admins", token: broker.AccountAdmin(t)},
	}

	for _, tt := range tests {
		t.Run(tt.name+" can't call Get or List", func(t *testing.T) {
			t.Parallel()

			ctx := servertest.TokenContext(t, tt.token)

			_, err := client.Get(ctx, accounts.GetRequest_builder{Id: new(identity.PlatformAccountID)}.Build())
			require.Equal(t, codes.PermissionDenied, status.Code(err), "Get: %v", err)

			_, err = client.List(ctx, accounts.ListRequest_builder{}.Build())
			require.Equal(t, codes.PermissionDenied, status.Code(err), "List: %v", err)
		})
	}
}
