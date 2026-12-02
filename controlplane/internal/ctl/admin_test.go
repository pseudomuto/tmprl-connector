package ctl_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

func TestAdminVisible(t *testing.T) {
	t.Parallel()

	// write saves a config with a global admin context "boss", a member
	// context "worker", and a context without roles, "plain", and returns
	// its path. current names the current context.
	write := func(t *testing.T, current string) string {
		t.Helper()

		path := filepath.Join(t.TempDir(), "ctl.yaml")
		require.NoError(t, config.Update(path, func(f *config.File) error {
			f.Put(config.Context{Name: "boss", Roles: []string{"ROLE_GLOBAL_ADMIN", "ROLE_ADMIN"}})
			f.Put(config.Context{Name: "worker", Roles: []string{"ROLE_MEMBER"}})
			f.Put(config.Context{Name: "plain"})
			f.CurrentContext = current
			return nil
		}))
		return path
	}

	tests := []struct {
		name string
		args func(path string) []string
		cur  string
		want bool
	}{
		{"a global admin current context shows it", func(string) []string { return nil }, "boss", true},
		{"a member current context hides it", func(string) []string { return nil }, "worker", false},
		{"a context without roles hides it", func(string) []string { return nil }, "plain", false},
		{
			"--context selects an admin over a member current context",
			func(string) []string { return []string{"--context", "boss"} }, "worker", true,
		},
		{
			"--context=name selects an admin over a member current context",
			func(string) []string { return []string{"--context=boss"} }, "worker", true,
		},
		{
			"--context selects a member over an admin current context",
			func(string) []string { return []string{"--context", "worker"} }, "boss", false,
		},
		{
			"an unknown --context hides it",
			func(string) []string { return []string{"--context", "nope"} }, "boss", false,
		},
		{
			"the arguments after -- are not flags",
			func(string) []string { return []string{"--", "--context", "boss"} }, "worker", false,
		},
		{
			"an unknown current context hides it",
			func(string) []string { return nil }, "gone", false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := write(t, tt.cur)
			require.Equal(t, tt.want, ctl.AdminVisible(tt.args(path), path))
		})
	}

	t.Run("--config overrides the default path", func(t *testing.T) {
		t.Parallel()

		path := write(t, "boss")
		require.True(t, ctl.AdminVisible([]string{"--config", path}, filepath.Join(t.TempDir(), "other.yaml")))
	})

	t.Run("--config=path overrides the default path", func(t *testing.T) {
		t.Parallel()

		path := write(t, "boss")
		require.True(t, ctl.AdminVisible([]string{"--config=" + path}, ""))
	})

	t.Run("an empty default path with no --config hides it", func(t *testing.T) {
		t.Parallel()

		require.False(t, ctl.AdminVisible(nil, ""))
	})

	t.Run("a missing file hides it", func(t *testing.T) {
		t.Parallel()

		require.False(t, ctl.AdminVisible(nil, filepath.Join(t.TempDir(), "missing.yaml")))
	})

	t.Run("a corrupt file hides it", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "ctl.yaml")
		require.NoError(t, os.WriteFile(path, []byte("{not: [valid"), 0o600))
		require.False(t, ctl.AdminVisible(nil, path))
	})

	t.Run("a group-readable file hides it", func(t *testing.T) {
		t.Parallel()

		path := write(t, "boss")
		require.NoError(t, os.Chmod(path, 0o640))
		require.False(t, ctl.AdminVisible(nil, path))
	})
}

func TestAdminGroup(t *testing.T) {
	t.Parallel()

	t.Run("ctl --help hides admin without the role", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		out, _, err := h.run("--help")
		require.NoError(t, err)
		require.NotContains(t, out, "Manage the control plane itself")
	})

	t.Run("ctl --help shows admin with the role", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		var out bytes.Buffer
		env := h.envWith(&out, &out)
		env.ShowAdmin = true
		require.NoError(t, ctl.NewCommand(env).Run(t.Context(), []string{"ctl", "--help"}))
		require.Contains(t, out.String(), "Manage the control plane itself")
	})

	t.Run("admin commands still run when hidden", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.Respond(accountsListResponse())

		_, _, err := h.run("admin", "accounts", "list")
		require.NoError(t, err)
		require.Len(t, h.Accounts.List.Requests(), 1)
	})

	t.Run("the server's refusal reaches a caller without the role", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Accounts.List.Fail(codes.PermissionDenied, "global admin required")

		_, _, err := h.run("admin", "accounts", "list")
		require.ErrorContains(t, err, "global admin required")
	})
}
