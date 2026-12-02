package ctl_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	identityadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
)

func TestAdminProviders(t *testing.T) {
	t.Parallel()

	const account = "m4y8r"

	t.Run("create sends the account and spec with the secret", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.AdminIdentity.Create.Respond(identityadminv1.CreateProviderResponse_builder{Provider: testProvider()}.Build())
		spec := writeSpecFile(t, "spec.yaml", providerYAML)
		secret := writeSpecFile(t, "secret", "s3cret\n")

		out, _, err := h.run("admin", "providers", "create", "--account", account, "-f", spec, "--client-secret-file", secret)
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)
		require.NotContains(t, out, "s3cret")

		reqs := h.AdminIdentity.Create.Requests()
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(identityadminv1.CreateProviderRequest_builder{
			AccountId: new(account),
			Spec:      expectedSpec("s3cret"),
		}.Build(), reqs[0]))
	})

	t.Run("get sends the account and ID", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.AdminIdentity.Get.Respond(identityadminv1.GetProviderResponse_builder{Provider: testProvider()}.Build())

		out, _, err := h.run("admin", "providers", "get", "--account", account, "acme")
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)

		reqs := h.AdminIdentity.Get.Requests()
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(
			identityadminv1.GetProviderRequest_builder{AccountId: new(account), Id: new("acme")}.Build(), reqs[0]))
	})

	t.Run("list sends the account and prints a row per provider", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.AdminIdentity.List.Respond(identityadminv1.ListProvidersResponse_builder{
			Providers: []*identityv1.Provider{testProvider()},
		}.Build())

		out, _, err := h.run("admin", "providers", "list", "--account", account)
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)

		reqs := h.AdminIdentity.List.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, account, reqs[0].GetAccountId())
	})

	t.Run("update sends the account, ID, and spec", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.AdminIdentity.Update.Respond(identityadminv1.UpdateProviderResponse_builder{Provider: testProvider()}.Build())
		spec := writeSpecFile(t, "spec.yaml", providerYAML)

		_, _, err := h.run("admin", "providers", "update", "--account", account, "-f", spec, "acme")
		require.NoError(t, err)

		reqs := h.AdminIdentity.Update.Requests()
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(identityadminv1.UpdateProviderRequest_builder{
			AccountId: new(account),
			Id:        new("acme"),
			Spec:      expectedSpec(""),
		}.Build(), reqs[0]))
	})

	t.Run("a spec with clientSecret is rejected without calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		withSecret := writeSpecFile(t, "bad.yaml", "name: x\noidc:\n  clientSecret: hunter2\n")

		_, _, err := h.run("admin", "providers", "create", "--account", account, "-f", withSecret)
		require.ErrorContains(t, err, "clientSecret")
		require.NotContains(t, err.Error(), "hunter2")
		require.Empty(t, h.AdminIdentity.Create.Requests())
	})

	t.Run("a missing or invalid --account fails before dialing", func(t *testing.T) {
		t.Parallel()

		for name, args := range map[string][]string{
			"create": {"create", "-f", "unused"},
			"get":    {"get", "acme"},
			"list":   {"list"},
			"update": {"update", "-f", "unused", "acme"},
			"delete": {"delete", "--yes", "acme"},
		} {
			t.Run(name+" without --account", func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)

				_, _, err := h.run(append([]string{"admin", "providers"}, args...)...)
				require.ErrorContains(t, err, "--account")
				require.Empty(t, h.Authorizations())
			})

			t.Run(name+" with an invalid --account", func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)

				_, _, err := h.run(append(append([]string{"admin", "providers"}, args...), "--account", "NOT VALID!")...)
				require.ErrorContains(t, err, "invalid --account")
				require.Empty(t, h.Authorizations())
			})
		}
	})

	t.Run("an RPC failure names the account and provider", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.AdminIdentity.Get.Fail(codes.NotFound, "no such provider")

		_, _, err := h.run("admin", "providers", "get", "--account", account, "acme")
		require.ErrorContains(t, err, `getting provider "acme"`)
		require.ErrorContains(t, err, "no such provider")
	})

	t.Run("a permission error says a global admin is needed", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.AdminIdentity.List.Fail(codes.PermissionDenied, "global admin required")

		_, _, err := h.run("admin", "providers", "list", "--account", account)
		require.Contains(t, client.Describe(err), "\nthis needs a global admin; check `ctl whoami`")
		require.NotContains(t, client.Describe(err), "account admin")
	})

	t.Run("get without an ID fails before calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "providers", "get", "--account", account)
		require.ErrorContains(t, err, "provider ID")
		require.Empty(t, h.AdminIdentity.Get.Requests())
	})
}

func TestAdminProvidersDelete(t *testing.T) {
	t.Parallel()

	const account = "m4y8r"

	deleted := identityadminv1.DeleteProviderResponse_builder{Provider: testProvider()}.Build()

	t.Run("answering n at the prompt deletes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("n\n")
		h.AdminIdentity.Delete.Respond(deleted)

		out, _, err := h.run("admin", "providers", "delete", "--account", account, "acme")
		require.NoError(t, err)
		require.Equal(t, "Delete provider \"acme\"? [y/N] Aborted.\n", out)
		require.Empty(t, h.AdminIdentity.Delete.Requests())
	})

	t.Run("answering y at the prompt deletes the provider", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("y\n")
		h.AdminIdentity.Delete.Respond(deleted)

		_, _, err := h.run("admin", "providers", "delete", "--account", account, "acme")
		require.NoError(t, err)

		reqs := h.AdminIdentity.Delete.Requests()
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(
			identityadminv1.DeleteProviderRequest_builder{AccountId: new(account), Id: new("acme")}.Build(), reqs[0]))
	})

	t.Run("--yes deletes without asking", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.AdminIdentity.Delete.Respond(deleted)

		out, _, err := h.run("admin", "providers", "delete", "--account", account, "acme", "--yes")
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)
		require.Len(t, h.AdminIdentity.Delete.Requests(), 1)
	})

	t.Run("without a terminal it refuses to delete without --yes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "providers", "delete", "--account", account, "acme")
		require.EqualError(t, err, "refusing to delete without --yes when not on a terminal")
		require.Empty(t, h.AdminIdentity.Delete.Requests())
	})
}
