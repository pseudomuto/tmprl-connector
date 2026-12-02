package ctl_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/yaml"

	accountsv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
)

var errBoom = errors.New("boom")

const (
	accountsHeader = "ID     NAME  CREATED               DELETED\n"
	activeRow      = "k3x9q  Acme  2026-03-04T05:06:07Z  \n"
	deletedRow     = "m4y8r  Gone  2026-03-04T05:06:07Z  2026-04-05T06:07:08Z\n"
)

func testAccount(id, name string) *accountsv1.Account {
	return accountsv1.Account_builder{
		Id:        &id,
		Name:      &name,
		CreatedAt: timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)),
	}.Build()
}

func deletedTestAccount() *accountsv1.Account {
	a := testAccount("m4y8r", "Gone")
	a.SetDeletedAt(timestamppb.New(time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)))
	return a
}

func accountsListResponse() *accountsv1.ListResponse {
	return accountsv1.ListResponse_builder{Accounts: []*accountsv1.Account{testAccount("k3x9q", "Acme")}}.Build()
}

func TestAdminAccounts(t *testing.T) {
	t.Parallel()

	t.Run("create sends the name and prints the account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.Create.Respond(accountsv1.CreateResponse_builder{Account: testAccount("k3x9q", "Acme")}.Build())

		out, _, err := h.run("admin", "accounts", "create", "--name", "Acme")
		require.NoError(t, err)
		require.Equal(t, accountsHeader+activeRow, out)

		reqs := h.Accounts.Create.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "Acme", reqs[0].GetName())
	})

	t.Run("create requires --name", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "accounts", "create")
		require.Error(t, err)
		require.Empty(t, h.Accounts.Create.Requests())
	})

	t.Run("get sends the ID and prints a deleted account's time", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.Get.Respond(accountsv1.GetResponse_builder{Account: deletedTestAccount()}.Build())

		out, _, err := h.run("admin", "accounts", "get", "m4y8r")
		require.NoError(t, err)
		require.Equal(t, accountsHeader+deletedRow, out)

		reqs := h.Accounts.Get.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "m4y8r", reqs[0].GetId())
	})

	t.Run("get without an ID says how to use it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "accounts", "get")
		require.ErrorContains(t, err, "expected exactly one account ID")
		require.Empty(t, h.Accounts.Get.Requests())
	})

	t.Run("list prints every account and leaves out deleted ones by default", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.Respond(accountsListResponse())

		out, _, err := h.run("admin", "accounts", "list")
		require.NoError(t, err)
		require.Equal(t, accountsHeader+activeRow, out)

		reqs := h.Accounts.List.Requests()
		require.Len(t, reqs, 1)
		require.False(t, reqs[0].GetIncludeDeleted())
		require.Empty(t, reqs[0].GetPageToken())
	})

	t.Run("list --include-deleted asks for deleted accounts", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.Respond(accountsv1.ListResponse_builder{
			Accounts: []*accountsv1.Account{testAccount("k3x9q", "Acme"), deletedTestAccount()},
		}.Build())

		out, _, err := h.run("admin", "accounts", "list", "--include-deleted")
		require.NoError(t, err)
		require.Equal(t, accountsHeader+activeRow+deletedRow, out)
		require.True(t, h.Accounts.List.Requests()[0].GetIncludeDeleted())
	})

	t.Run("list follows every page", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.RespondWith(func(r *accountsv1.ListRequest) (*accountsv1.ListResponse, error) {
			if r.GetPageToken() == "" {
				return accountsv1.ListResponse_builder{
					Accounts:      []*accountsv1.Account{testAccount("k3x9q", "Acme")},
					NextPageToken: new("tok-2"),
				}.Build(), nil
			}
			return accountsv1.ListResponse_builder{Accounts: []*accountsv1.Account{deletedTestAccount()}}.Build(), nil
		})

		out, _, err := h.run("admin", "accounts", "list", "--include-deleted")
		require.NoError(t, err)
		require.Equal(t, accountsHeader+activeRow+deletedRow, out)

		reqs := h.Accounts.List.Requests()
		require.Len(t, reqs, 2)
		require.Empty(t, reqs[0].GetPageToken())
		require.Equal(t, "tok-2", reqs[1].GetPageToken())
		require.True(t, reqs[1].GetIncludeDeleted())
	})

	t.Run("list -o yaml prints one document of all pages", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.RespondWith(func(r *accountsv1.ListRequest) (*accountsv1.ListResponse, error) {
			if r.GetPageToken() == "" {
				return accountsv1.ListResponse_builder{
					Accounts:      []*accountsv1.Account{testAccount("k3x9q", "Acme")},
					NextPageToken: new("tok-2"),
				}.Build(), nil
			}
			return accountsv1.ListResponse_builder{Accounts: []*accountsv1.Account{deletedTestAccount()}}.Build(), nil
		})

		out, _, err := h.run("-o", "yaml", "admin", "accounts", "list")
		require.NoError(t, err)

		var doc struct {
			Accounts      []map[string]any `json:"accounts"`
			NextPageToken string           `json:"nextPageToken"`
		}
		require.NoError(t, yaml.Unmarshal([]byte(out), &doc))
		require.Len(t, doc.Accounts, 2)
		require.Equal(t, "m4y8r", doc.Accounts[1]["id"])
		require.Empty(t, doc.NextPageToken)
	})

	t.Run("list stops with the error when a later page fails", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.RespondWith(func(r *accountsv1.ListRequest) (*accountsv1.ListResponse, error) {
			if r.GetPageToken() == "" {
				return accountsv1.ListResponse_builder{
					Accounts:      []*accountsv1.Account{testAccount("k3x9q", "Acme")},
					NextPageToken: new("tok-2"),
				}.Build(), nil
			}
			return nil, errBoom
		})

		out, _, err := h.run("admin", "accounts", "list")
		require.ErrorContains(t, err, "listing accounts")
		require.Empty(t, out)
	})

	t.Run("list fails when the server repeats a page token", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.RespondWith(func(*accountsv1.ListRequest) (*accountsv1.ListResponse, error) {
			return accountsv1.ListResponse_builder{
				Accounts:      []*accountsv1.Account{testAccount("k3x9q", "Acme")},
				NextPageToken: new("same"),
			}.Build(), nil
		})

		out, _, err := h.run("admin", "accounts", "list")
		require.ErrorContains(t, err, "same page token")
		require.Empty(t, out)
		require.Len(t, h.Accounts.List.Requests(), 2)
	})

	t.Run("update sends the ID and name and prints the account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.Update.Respond(accountsv1.UpdateResponse_builder{Account: testAccount("k3x9q", "Acme")}.Build())

		out, _, err := h.run("admin", "accounts", "update", "k3x9q", "--name", "Acme")
		require.NoError(t, err)
		require.Equal(t, accountsHeader+activeRow, out)

		reqs := h.Accounts.Update.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "k3x9q", reqs[0].GetId())
		require.Equal(t, "Acme", reqs[0].GetName())
	})

	t.Run("delete with --yes sends the ID and prints the account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.Delete.Respond(accountsv1.DeleteResponse_builder{Account: deletedTestAccount()}.Build())

		out, _, err := h.run("admin", "accounts", "delete", "m4y8r", "--yes")
		require.NoError(t, err)
		require.Equal(t, accountsHeader+deletedRow, out)
		require.Equal(t, "m4y8r", h.Accounts.Delete.Requests()[0].GetId())
	})

	t.Run("delete without --yes on a non-terminal refuses", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "accounts", "delete", "m4y8r")
		require.ErrorContains(t, err, "--yes")
		require.Empty(t, h.Accounts.Delete.Requests())
	})

	t.Run("delete asks first on a terminal and stops on no", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("n\n")

		out, _, err := h.run("admin", "accounts", "delete", "m4y8r")
		require.NoError(t, err)
		require.Contains(t, out, "Delete account \"m4y8r\"?")
		require.Empty(t, h.Accounts.Delete.Requests())
	})

	t.Run("undelete sends the ID and prints the account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.Undelete.Respond(accountsv1.UndeleteResponse_builder{Account: testAccount("m4y8r", "Gone")}.Build())

		out, _, err := h.run("admin", "accounts", "undelete", "m4y8r")
		require.NoError(t, err)
		require.Contains(t, out, "m4y8r")
		require.Equal(t, "m4y8r", h.Accounts.Undelete.Requests()[0].GetId())
	})

	t.Run("a permission error says a global admin is needed", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.Get.Fail(codes.PermissionDenied, "global admin required")

		_, _, err := h.run("admin", "accounts", "get", "zzzzz")
		require.Equal(t,
			"getting account \"zzzzz\": PermissionDenied: global admin required\n"+
				"this needs a global admin; check `ctl whoami`",
			client.Describe(err))
	})

	t.Run("a server error comes back naming what failed", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.Get.Fail(codes.NotFound, "no such account")

		_, _, err := h.run("admin", "accounts", "get", "zzzzz")
		require.ErrorContains(t, err, "getting account \"zzzzz\"")
		require.ErrorContains(t, err, "no such account")
	})
}
