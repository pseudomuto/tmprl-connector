package ctl_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

func TestContexts(t *testing.T) {
	t.Parallel()

	t.Run("login saves the context and makes it current", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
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

	t.Run("login stores the CA file as an absolute path", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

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

	t.Run("use switches and refuses unknown names", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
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

	t.Run("contexts marks the current one and expired tokens", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		require.NoError(t, config.Update(h.ConfigPath, func(f *config.File) error {
			c := h.context("m7p2w", time.Now().Add(-time.Hour))
			c.Name = "staging"
			c.Token.RefreshToken = "refresh"
			f.Put(c)
			return nil
		}))

		stdout, _, err := h.run("contexts")
		require.NoError(t, err)

		want := "CURRENT  NAME     ACCOUNT  URL" + pad(h.DiscoveryURL, "URL") + "  STATUS\n" +
			"*        k3x9q    k3x9q    " + h.DiscoveryURL + "  valid\n" +
			"         staging  m7p2w    " + h.DiscoveryURL + "  expired\n"
		require.Equal(t, want, stdout)
	})

	t.Run("logout clears the token; --forget removes the context", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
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
