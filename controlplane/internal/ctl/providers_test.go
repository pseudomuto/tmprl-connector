package ctl_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
)

const providerYAML = `name: Acme SSO
requireRoleClaim: true
oidc:
  issuer: https://idp.example.com
  clientId: tmprl
  scopes: [openid, groups]
  groupsFromClaims:
    - claims: [roles]
      delimiter: ","
      prefix: "acme-"
roleClaims:
  - name: groups
    value: admins
    role: ROLE_ADMIN
  - name: groups
    value: staff
    role: ROLE_MEMBER
`

// expectedSpec is the spec providerYAML describes. An empty secret leaves the
// field unset, as the CLI does when no secret file is given.
func expectedSpec(secret string) *identityv1.ProviderSpec {
	var clientSecret *string
	if secret != "" {
		clientSecret = &secret
	}

	return identityv1.ProviderSpec_builder{
		Name:             new("Acme SSO"),
		RequireRoleClaim: new(true),
		Oidc: identityv1.OIDCConnector_builder{
			Issuer:       new("https://idp.example.com"),
			ClientId:     new("tmprl"),
			ClientSecret: clientSecret,
			Scopes:       []string{"openid", "groups"},
			GroupsFromClaims: []*identityv1.OIDCConnector_GroupFromClaims{
				identityv1.OIDCConnector_GroupFromClaims_builder{
					Claims:    []string{"roles"},
					Delimiter: new(","),
					Prefix:    new("acme-"),
				}.Build(),
			},
		}.Build(),
		RoleClaims: []*identityv1.RoleClaim{
			identityv1.RoleClaim_builder{Name: new("groups"), Value: new("admins"), Role: identityv1.Role_ROLE_ADMIN.Enum()}.Build(),
			identityv1.RoleClaim_builder{Name: new("groups"), Value: new("staff"), Role: identityv1.Role_ROLE_MEMBER.Enum()}.Build(),
		},
	}.Build()
}

func testProvider() *identityv1.Provider {
	return identityv1.Provider_builder{
		Id:        new("acme"),
		AccountId: new("k3x9q"),
		Spec:      expectedSpec(""),
	}.Build()
}

func writeSpecFile(t *testing.T, name, content string) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

const (
	providerHeader = "ID    NAME      ISSUER                   ROLE CLAIMS\n"
	providerRow    = "acme  Acme SSO  https://idp.example.com  groups=admins:admin, groups=staff:member\n"
)

func TestProviders(t *testing.T) {
	t.Parallel()

	t.Run("create sends the spec with the secret from a file, trimming a trailing CRLF", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Create.Respond(identityv1.CreateProviderResponse_builder{Provider: testProvider()}.Build())
		spec := writeSpecFile(t, "p.yaml", providerYAML)
		secret := writeSpecFile(t, "secret", "s3cret\r\n")

		out, _, err := h.run("providers", "create", "-f", spec, "--client-secret-file", secret)
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)

		reqs := h.Identity.Create.Requests()
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(expectedSpec("s3cret"), reqs[0].GetSpec()), reqs[0].GetSpec())
	})

	t.Run("create trims a single trailing LF", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Create.Respond(identityv1.CreateProviderResponse_builder{Provider: testProvider()}.Build())
		spec := writeSpecFile(t, "p.yaml", providerYAML)
		secret := writeSpecFile(t, "secret", "s3cret\n")

		_, _, err := h.run("providers", "create", "-f", spec, "--client-secret-file", secret)
		require.NoError(t, err)
		require.True(t, proto.Equal(expectedSpec("s3cret"), h.Identity.Create.Requests()[0].GetSpec()))
	})

	t.Run("create reads the secret from stdin for -", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Create.Respond(identityv1.CreateProviderResponse_builder{Provider: testProvider()}.Build())
		h.Stdin.WriteString("from-stdin\n")
		spec := writeSpecFile(t, "p.yaml", providerYAML)

		_, _, err := h.run("providers", "create", "-f", spec, "--client-secret-file", "-")
		require.NoError(t, err)
		require.True(t, proto.Equal(expectedSpec("from-stdin"), h.Identity.Create.Requests()[0].GetSpec()))
	})

	t.Run("a spec with clientSecret is rejected without calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		withSecret := writeSpecFile(t, "secret.yaml",
			"name: x\noidc:\n  issuer: https://idp.example.com\n  clientId: c\n  clientSecret: hunter2\n")

		_, _, err := h.run("providers", "create", "-f", withSecret)
		require.EqualError(t, err, "clientSecret can't be in "+withSecret+"; pass --client-secret-file")
		require.NotContains(t, err.Error(), "hunter2")
		require.Empty(t, h.Identity.Create.Requests())
	})

	t.Run("an unknown key is an error naming the file", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		spec := writeSpecFile(t, "bad.yaml", "name: x\nbogus: 1\n")

		_, _, err := h.run("providers", "create", "-f", spec)
		require.ErrorContains(t, err, spec)
		require.ErrorContains(t, err, "bogus")
		require.Empty(t, h.Identity.Create.Requests())
	})

	t.Run("a missing spec file is an error naming the file", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		missing := filepath.Join(t.TempDir(), "nope.yaml")

		_, _, err := h.run("providers", "create", "-f", missing)
		require.ErrorContains(t, err, missing)
		require.Empty(t, h.Identity.Create.Requests())
	})

	t.Run("an unreadable secret file errors without calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		spec := writeSpecFile(t, "p.yaml", providerYAML)
		missing := filepath.Join(t.TempDir(), "nope")

		_, _, err := h.run("providers", "create", "-f", spec, "--client-secret-file", missing)
		require.ErrorContains(t, err, missing)
		require.Empty(t, h.Identity.Create.Requests())
	})

	t.Run("an empty secret is rejected on create and update without calling the server", func(t *testing.T) {
		t.Parallel()

		for _, cmd := range []string{"create", "update"} {
			for name, content := range map[string]string{"empty file": "", "newline-only file": "\n"} {
				t.Run(cmd+" with an "+name, func(t *testing.T) {
					t.Parallel()
					h := newHarness(t)
					spec := writeSpecFile(t, "p.yaml", providerYAML)
					secret := writeSpecFile(t, "secret", content)

					args := []string{"providers", cmd}
					if cmd == "update" {
						args = append(args, "acme")
					}
					_, _, err := h.run(append(args, "-f", spec, "--client-secret-file", secret)...)
					require.ErrorContains(t, err, "client secret file "+secret+" is empty")
					require.Empty(t, h.Identity.Create.Requests())
					require.Empty(t, h.Identity.Update.Requests())
				})
			}

			t.Run(cmd+" with empty stdin", func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				spec := writeSpecFile(t, "p.yaml", providerYAML)

				args := []string{"providers", cmd}
				if cmd == "update" {
					args = append(args, "acme")
				}
				_, _, err := h.run(append(args, "-f", spec, "--client-secret-file", "-")...)
				require.ErrorContains(t, err, "client secret from stdin is empty")
				require.Empty(t, h.Identity.Create.Requests())
				require.Empty(t, h.Identity.Update.Requests())
			})
		}
	})

	t.Run("a lone trailing CR is part of the secret", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Create.Respond(identityv1.CreateProviderResponse_builder{Provider: testProvider()}.Build())
		spec := writeSpecFile(t, "p.yaml", providerYAML)
		secret := writeSpecFile(t, "secret", "abc\r")

		_, _, err := h.run("providers", "create", "-f", spec, "--client-secret-file", secret)
		require.NoError(t, err)
		require.True(t, proto.Equal(expectedSpec("abc\r"), h.Identity.Create.Requests()[0].GetSpec()))
	})

	t.Run("create without -f fails", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("providers", "create")
		require.Error(t, err)
		require.Empty(t, h.Identity.Create.Requests())
	})

	t.Run("update sends the ID and spec, with an empty secret when none is given", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Update.Respond(identityv1.UpdateProviderResponse_builder{Provider: testProvider()}.Build())
		spec := writeSpecFile(t, "p.yaml", providerYAML)

		out, _, err := h.run("providers", "update", "acme", "-f", spec)
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)

		reqs := h.Identity.Update.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "acme", reqs[0].GetId())
		require.Empty(t, reqs[0].GetSpec().GetOidc().GetClientSecret())
		require.True(t, proto.Equal(expectedSpec(""), reqs[0].GetSpec()))
	})

	t.Run("update sends the secret from a file", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Update.Respond(identityv1.UpdateProviderResponse_builder{Provider: testProvider()}.Build())
		spec := writeSpecFile(t, "p.yaml", providerYAML)
		secret := writeSpecFile(t, "secret", "new\n")

		_, _, err := h.run("providers", "update", "acme", "-f", spec, "--client-secret-file", secret)
		require.NoError(t, err)
		require.Equal(t, "new", h.Identity.Update.Requests()[0].GetSpec().GetOidc().GetClientSecret())
	})

	t.Run("update without an ID fails before calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		spec := writeSpecFile(t, "p.yaml", providerYAML)

		_, _, err := h.run("providers", "update", "-f", spec)
		require.ErrorContains(t, err, "provider ID")
		require.Empty(t, h.Identity.Update.Requests())
	})

	t.Run("get sends the ID and prints the provider", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Get.Respond(identityv1.GetProviderResponse_builder{Provider: testProvider()}.Build())

		out, _, err := h.run("providers", "get", "acme")
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)
		require.Equal(t, "acme", h.Identity.Get.Requests()[0].GetId())
	})

	t.Run("get without an ID fails before calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("providers", "get")
		require.ErrorContains(t, err, "provider ID")
		require.Empty(t, h.Identity.Get.Requests())
	})

	t.Run("list prints a row per provider", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.List.Respond(identityv1.ListProvidersResponse_builder{Providers: []*identityv1.Provider{
			testProvider(),
			identityv1.Provider_builder{Id: new("bare"), Spec: identityv1.ProviderSpec_builder{
				Name: new("Bare"),
				Oidc: identityv1.OIDCConnector_builder{Issuer: new("https://b.example.com")}.Build(),
			}.Build()}.Build(),
		}}.Build())

		out, _, err := h.run("providers", "list")
		require.NoError(t, err)
		require.Equal(t,
			"ID    NAME      ISSUER                   ROLE CLAIMS\n"+providerRow+
				"bare  Bare      https://b.example.com    \n", out)
	})

	t.Run("get prints JSON without a client secret field", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Get.Respond(identityv1.GetProviderResponse_builder{Provider: testProvider()}.Build())

		out, _, err := h.run("-o", "json", "providers", "get", "acme")
		require.NoError(t, err)
		require.Contains(t, out, `"https://idp.example.com"`)
		require.NotContains(t, out, "clientSecret")
	})

	t.Run("an RPC failure names the provider", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Get.Fail(5, "no such provider")

		_, _, err := h.run("providers", "get", "acme")
		require.ErrorContains(t, err, `getting provider "acme"`)
	})
}

func TestProvidersDelete(t *testing.T) {
	t.Parallel()

	deleted := identityv1.DeleteProviderResponse_builder{Provider: testProvider()}.Build()

	t.Run("answering n at the prompt deletes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("n\n")
		h.Identity.Delete.Respond(deleted)

		out, _, err := h.run("providers", "delete", "acme")
		require.NoError(t, err)
		require.Equal(t, "Delete provider \"acme\"? [y/N] Aborted.\n", out)
		require.Empty(t, h.Identity.Delete.Requests())
	})

	t.Run("answering y at the prompt deletes the provider", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("y\n")
		h.Identity.Delete.Respond(deleted)

		_, _, err := h.run("providers", "delete", "acme")
		require.NoError(t, err)
		require.Equal(t, "acme", h.Identity.Delete.Requests()[0].GetId())
	})

	t.Run("--yes deletes without asking", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Delete.Respond(deleted)

		out, _, err := h.run("providers", "delete", "acme", "--yes")
		require.NoError(t, err)
		require.Equal(t, providerHeader+providerRow, out)
		require.Len(t, h.Identity.Delete.Requests(), 1)
	})

	t.Run("without a terminal it refuses to delete without --yes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Identity.Delete.Respond(deleted)

		_, _, err := h.run("providers", "delete", "acme")
		require.EqualError(t, err, "refusing to delete without --yes when not on a terminal")
		require.Empty(t, h.Identity.Delete.Requests())
	})

	t.Run("delete without an ID fails before calling the server", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("providers", "delete", "--yes")
		require.ErrorContains(t, err, "provider ID")
		require.Empty(t, h.Identity.Delete.Requests())
	})
}
