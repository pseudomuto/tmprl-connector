package ctl_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"

	callerv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

func TestContexts(t *testing.T) {
	t.Parallel()

	t.Run("login saves the context and makes it current", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.signsInAs("m7p2w")
		expiry := time.Now().Add(time.Hour).Truncate(time.Second)
		h.Login.Token = config.Token{IDToken: "new-id", RefreshToken: "new-refresh", Expiry: expiry}

		stdout, _, err := h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.NoError(t, err)
		require.Equal(t, "Logged in to m7p2w as context \"m7p2w\".\n", stdout)

		f := h.config()
		require.Equal(t, "m7p2w", f.CurrentContext)
		c, err := f.Get("m7p2w")
		require.NoError(t, err)
		require.Equal(t, "m7p2w", c.Account)
		require.Equal(t, harnessIssuer, c.Issuer)
		require.Equal(t, h.GRPCAddress, c.GRPCAddress)
		require.Equal(t, h.DiscoveryURL, c.URL)
		require.Equal(t, h.CAFile, c.CAFile)
		require.Equal(t, "new-id", c.Token.IDToken)
		require.Equal(t, "new-refresh", c.Token.RefreshToken)
		require.True(t, expiry.Equal(c.Token.Expiry))

		calls := h.Login.Calls()
		require.Len(t, calls, 1)
		require.Equal(t, harnessIssuer, calls[0].Issuer)
		require.Equal(t, "m7p2w", calls[0].Account)
	})

	t.Run("login stores the roles WhoAmI returns", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Login.Token = config.Token{IDToken: "new-id", Expiry: time.Now().Add(time.Hour)}
		h.Caller.Who.Respond(callerv1.WhoAmIResponse_builder{
			AccountId: new("m7p2w"),
			Roles:     []callerv1.Role{callerv1.Role_ROLE_ADMIN, callerv1.Role_ROLE_GLOBAL_ADMIN},
		}.Build())

		_, _, err := h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.NoError(t, err)

		c, err := h.config().Get("m7p2w")
		require.NoError(t, err)
		require.Equal(t, []string{"ROLE_ADMIN", "ROLE_GLOBAL_ADMIN"}, c.Roles)
		require.Len(t, h.Caller.Who.Requests(), 1)
		require.Equal(t, []string{"Bearer new-id"}, h.Authorizations())
	})

	t.Run("a failed WhoAmI saves nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Login.Token = config.Token{IDToken: "new-id", Expiry: time.Now().Add(time.Hour)}
		h.Caller.Who.Fail(codes.NotFound, "no such account")
		before, err := os.ReadFile(h.ConfigPath)
		require.NoError(t, err)

		_, _, err = h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.ErrorContains(t, err, "checking your roles")

		after, err := os.ReadFile(h.ConfigPath)
		require.NoError(t, err)
		require.Equal(t, string(before), string(after))
	})

	t.Run("a rejected WhoAmI hints at role claims, not at logging in again", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Login.Token = config.Token{IDToken: "new-id", Expiry: time.Now().Add(time.Hour)}
		h.Caller.Who.Fail(codes.Unauthenticated, "token rejected")

		_, _, err := h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.Error(t, err)

		msg := client.Describe(err)
		require.Contains(t, msg, "Unauthenticated: token rejected")
		require.Contains(t, msg,
			"\nthe control plane rejected this sign-in; check your identity provider's role claims")
		require.NotContains(t, msg, "run ctl login again")
	})

	t.Run("login fails when WhoAmI names another account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Login.Token = config.Token{IDToken: "new-id", Expiry: time.Now().Add(time.Hour)}
		h.Caller.Who.Respond(callerv1.WhoAmIResponse_builder{
			AccountId: new("zzzzz"),
			Roles:     []callerv1.Role{callerv1.Role_ROLE_MEMBER},
		}.Build())
		before, err := os.ReadFile(h.ConfigPath)
		require.NoError(t, err)

		_, _, err = h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.ErrorContains(t, err, `signed in to account "zzzzz", not "m7p2w"`)

		after, err := os.ReadFile(h.ConfigPath)
		require.NoError(t, err)
		require.Equal(t, string(before), string(after))
	})

	t.Run("login stores the CA file as an absolute path", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.signsInAs("m7p2w")

		cwd, err := os.Getwd()
		require.NoError(t, err)
		rel, err := filepath.Rel(cwd, h.CAFile)
		require.NoError(t, err)
		require.False(t, filepath.IsAbs(rel))

		_, _, err = h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", rel)
		require.NoError(t, err)

		c, err := h.config().Get("m7p2w")
		require.NoError(t, err)
		require.Equal(t, h.CAFile, c.CAFile)
	})

	t.Run("a failed login saves nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Login.Err = errors.New("the user cancelled")
		before, err := os.ReadFile(h.ConfigPath)
		require.NoError(t, err)

		_, _, err = h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.ErrorContains(t, err, "the user cancelled")

		after, err := os.ReadFile(h.ConfigPath)
		require.NoError(t, err)
		require.Equal(t, string(before), string(after))
		require.Equal(t, harnessAccount, h.config().CurrentContext)
		require.Len(t, h.config().Contexts, 1)
	})

	t.Run("login --name keeps two contexts for one account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.signsInAs("m7p2w")
		args := []string{"login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile}

		_, _, err := h.run(args...)
		require.NoError(t, err)
		stdout, _, err := h.run(append(args, "--name", "staging")...)
		require.NoError(t, err)
		require.Equal(t, "Logged in to m7p2w as context \"staging\".\n", stdout)

		f := h.config()
		require.Equal(t, "staging", f.CurrentContext)
		require.Len(t, f.Contexts, 3)
		for _, name := range []string{harnessAccount, "m7p2w", "staging"} {
			_, err := f.Get(name)
			require.NoError(t, err, name)
		}
	})

	t.Run("login rejects an invalid account ID", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("login", "--account", "Not An ID", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.ErrorContains(t, err, "account")
		require.Empty(t, h.Login.Calls())
	})

	t.Run("login with a group-readable config fails before any network call", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		require.NoError(t, os.Chmod(h.ConfigPath, 0o640))

		// The URL can't be reached: reaching it would be a different error.
		_, _, err := h.run("login", "--account", "m7p2w", "--url", "https://127.0.0.1:1")
		require.ErrorContains(t, err, "readable by others")
		require.Empty(t, h.Login.Calls())
	})

	t.Run("login without a login method fails before any network call", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		env := h.env()
		env.Login = nil

		err := ctl.NewCommand(env).Run(t.Context(),
			[]string{"ctl", "login", "--account", "m7p2w", "--url", "https://127.0.0.1:1"})
		require.ErrorContains(t, err, "no way to log in")
	})

	t.Run("use switches and refuses unknown names", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.signsInAs("m7p2w")
		_, _, err := h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.NoError(t, err)

		stdout, _, err := h.run("use", harnessAccount)
		require.NoError(t, err)
		require.Equal(t, "Switched to context \""+harnessAccount+"\".\n", stdout)
		require.Equal(t, harnessAccount, h.config().CurrentContext)

		_, _, err = h.run("use", "nope")
		require.ErrorContains(t, err, `"nope"`)
		require.ErrorContains(t, err, "k3x9q, m7p2w")
		require.Equal(t, harnessAccount, h.config().CurrentContext)
	})

	t.Run("contexts shows roles", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		require.NoError(t, config.Update(h.ConfigPath, func(f *config.File) error {
			c, err := f.Get(harnessAccount)
			c.Roles = []string{"ROLE_GLOBAL_ADMIN"}
			return err
		}))

		stdout, _, err := h.run("contexts")
		require.NoError(t, err)

		want := "CURRENT  NAME   ACCOUNT  URL" + pad(h.DiscoveryURL, "URL") + "  ROLES         STATUS\n" +
			"*        k3x9q  k3x9q    " + h.DiscoveryURL + "  GLOBAL_ADMIN  valid\n"
		require.Equal(t, want, stdout)
	})

	t.Run("contexts marks the current one, expired tokens, and logged out contexts", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		require.NoError(t, config.Update(h.ConfigPath, func(f *config.File) error {
			c := h.context("m7p2w", time.Now().Add(-time.Hour))
			c.Name = "staging"
			c.Token.RefreshToken = "refresh"
			c.Roles = []string{"ROLE_ADMIN", "ROLE_MEMBER"}
			f.Put(c)

			out := h.context("p4q8r", time.Time{})
			out.Token = config.Token{}
			f.Put(out)
			return nil
		}))

		stdout, _, err := h.run("contexts")
		require.NoError(t, err)

		want := "CURRENT  NAME     ACCOUNT  URL" + pad(h.DiscoveryURL, "URL") + "  ROLES         STATUS\n" +
			"*        k3x9q    k3x9q    " + h.DiscoveryURL + "                valid\n" +
			"         staging  m7p2w    " + h.DiscoveryURL + "  ADMIN,MEMBER  expired\n" +
			"         p4q8r    p4q8r    " + h.DiscoveryURL + "                logged out\n"
		require.Equal(t, want, stdout)
	})

	t.Run("logout clears the token; --forget removes the context", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.signsInAs("m7p2w")
		_, _, err := h.run("login", "--account", "m7p2w", "--url", h.DiscoveryURL, "--ca-file", h.CAFile)
		require.NoError(t, err)

		stdout, _, err := h.run("logout")
		require.NoError(t, err)
		require.Equal(t, "Logged out of context \"m7p2w\".\n", stdout)
		c, err := h.config().Get("m7p2w")
		require.NoError(t, err)
		require.Equal(t, config.Token{}, c.Token)
		require.Equal(t, "m7p2w", h.config().CurrentContext)

		stdout, _, err = h.run("logout", harnessAccount, "--forget")
		require.NoError(t, err)
		require.Equal(t, "Removed context \""+harnessAccount+"\".\n", stdout)
		_, err = h.config().Get(harnessAccount)
		require.Error(t, err)
		require.Len(t, h.config().Contexts, 1)

		_, _, err = h.run("logout", "nope")
		require.ErrorContains(t, err, `"nope"`)
	})

	for _, format := range []string{"json", "yaml"} {
		t.Run("contexts refuses "+format+" output rather than print a table", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)

			stdout, _, err := h.run("-o", format, "contexts")
			require.EqualError(t, err, "contexts only supports table output")
			require.Empty(t, stdout)
		})
	}

	t.Run("global flags work after the subcommand", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Sites.List.Respond(sitesv1.ListSitesResponse_builder{Sites: []*sitesv1.Site{testSite()}}.Build())

		stdout, _, err := h.run("contexts", "-o", "table")
		require.NoError(t, err)
		require.Contains(t, stdout, "CURRENT")

		stdout, _, err = h.run("sites", "list", "-o", "json")
		require.NoError(t, err)
		var got sitesv1.ListSitesResponse
		require.NoError(t, protojson.Unmarshal([]byte(stdout), &got))
		require.Len(t, got.GetSites(), 1)
	})

	t.Run("an unknown output format after the subcommand is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("contexts", "-o", "xml")
		require.ErrorContains(t, err, `"xml"`)
		require.ErrorContains(t, err, "table, json, or yaml")
	})

	t.Run("an unknown output format is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("-o", "xml", "contexts")
		require.ErrorContains(t, err, `"xml"`)
		require.ErrorContains(t, err, "table, json, or yaml")
	})
}

// pad returns the spaces that follow header in a column as wide as value.
func pad(value, header string) string {
	n := len(value) - len(header)
	out := make([]byte, n)
	for i := range out {
		out[i] = ' '
	}
	return string(out)
}

// signsInAs makes WhoAmI answer a member of account, as login checks it
// matches --account.
func (h *harness) signsInAs(account string) {
	h.Caller.Who.Respond(callerv1.WhoAmIResponse_builder{
		AccountId: &account,
		Roles:     []callerv1.Role{callerv1.Role_ROLE_MEMBER},
	}.Build())
}
