package config_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

func sample(name string) config.Context {
	return config.Context{
		Name:        name,
		URL:         "https://" + name + ".example.com",
		Account:     "acme",
		GRPCAddress: name + ".example.com:443",
		Issuer:      "https://" + name + ".example.com/auth",
		CAFile:      "/tmp/ca.pem",
		Token: config.Token{
			IDToken:      "id-" + name,
			RefreshToken: "refresh-" + name,
			Expiry:       time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
		},
	}
}

func TestDefaultPath(t *testing.T) {
	t.Run("DefaultPath honors TMPRL_CTL_CONFIG, then XDG_CONFIG_HOME, then ~/.config", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)

		t.Setenv("TMPRL_CTL_CONFIG", "/explicit/ctl.yaml")
		t.Setenv("XDG_CONFIG_HOME", "/xdg")
		got, err := config.DefaultPath()
		require.NoError(t, err)
		require.Equal(t, "/explicit/ctl.yaml", got)

		t.Setenv("TMPRL_CTL_CONFIG", "")
		got, err = config.DefaultPath()
		require.NoError(t, err)
		require.Equal(t, "/xdg/tmprl/ctl.yaml", got)

		t.Setenv("XDG_CONFIG_HOME", "")
		got, err = config.DefaultPath()
		require.NoError(t, err)
		require.Equal(t, filepath.Join(home, ".config", "tmprl", "ctl.yaml"), got)
	})
}

func TestFile(t *testing.T) {
	t.Parallel()

	t.Run("Update round-trips contexts and writes 0600", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "sub", "ctl.yaml")

		err := config.Update(path, func(f *config.File) error {
			f.Put(sample("a"))
			f.Put(sample("b"))
			f.CurrentContext = "b"
			return nil
		})
		require.NoError(t, err)

		got, err := config.Load(path)
		require.NoError(t, err)
		require.Equal(t, "b", got.CurrentContext)
		require.Equal(t, []config.Context{sample("a"), sample("b")}, got.Contexts)

		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		dir, err := os.Stat(filepath.Dir(path))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
		lock, err := os.Stat(path + ".lock")
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), lock.Mode().Perm())
	})

	t.Run("a missing file loads empty", func(t *testing.T) {
		t.Parallel()
		got, err := config.Load(filepath.Join(t.TempDir(), "nope.yaml"))
		require.NoError(t, err)
		require.Equal(t, &config.File{}, got)
	})

	t.Run("an empty or whitespace-only file loads empty", func(t *testing.T) {
		t.Parallel()
		for _, data := range []string{"", " \n\t\n"} {
			path := filepath.Join(t.TempDir(), "ctl.yaml")
			require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

			got, err := config.Load(path)
			require.NoError(t, err)
			require.Equal(t, &config.File{}, got)
		}
	})

	t.Run("a group-readable file is refused with the chmod fix", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "ctl.yaml")
		require.NoError(t, os.WriteFile(path, []byte("contexts: []\n"), 0o600))
		require.NoError(t, os.Chmod(path, 0o644))

		_, err := config.Load(path)
		require.ErrorContains(t, err, "chmod 600")
		require.ErrorContains(t, err, path)
		require.ErrorContains(t, err, "0644")
	})

	t.Run("a corrupt file is an error naming the path and is left untouched", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "ctl.yaml")
		require.NoError(t, os.WriteFile(path, []byte("contexts: ["), 0o600))

		err := config.Update(path, func(f *config.File) error {
			f.Put(sample("a"))
			return nil
		})
		require.ErrorContains(t, err, path)

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "contexts: [", string(data))
	})

	t.Run("a failing update writes nothing", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "ctl.yaml")

		boom := errors.New("boom")
		err := config.Update(path, func(f *config.File) error {
			f.Put(sample("a"))
			return boom
		})
		require.ErrorIs(t, err, boom)

		_, err = os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("a failed update leaves no temporary files", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name string
			fn   func(path string) func(*config.File) error
		}{
			{
				name: "fn fails",
				fn: func(string) func(*config.File) error {
					return func(f *config.File) error {
						f.Put(sample("a"))
						return errors.New("boom")
					}
				},
			},
			{
				name: "the save fails",
				// A non-empty directory where the file goes makes the
				// rename in save fail after the temp file is written.
				fn: func(path string) func(*config.File) error {
					return func(f *config.File) error {
						f.Put(sample("a"))
						if err := os.Remove(path); err != nil {
							return err
						}
						if err := os.Mkdir(path, 0o700); err != nil {
							return err
						}
						return os.WriteFile(filepath.Join(path, "x"), nil, 0o600)
					}
				},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				path := filepath.Join(dir, "ctl.yaml")
				require.NoError(t, config.Update(path, func(f *config.File) error {
					f.Put(sample("existing"))
					return nil
				}))

				require.Error(t, config.Update(path, tt.fn(path)))

				tmps, err := filepath.Glob(filepath.Join(dir, "*.tmp-*"))
				require.NoError(t, err)
				require.Empty(t, tmps)
			})
		}
	})

	t.Run("concurrent updates don't lose writes", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "ctl.yaml")

		const n = 20
		var wg sync.WaitGroup
		errs := make(chan error, n)
		for i := range n {
			wg.Go(func() {
				errs <- config.Update(path, func(f *config.File) error {
					f.Put(sample(fmt.Sprintf("ctx-%d", i)))
					return nil
				})
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}

		got, err := config.Load(path)
		require.NoError(t, err)
		require.Len(t, got.Contexts, n)
	})

	t.Run("Put replaces a context with the same name", func(t *testing.T) {
		t.Parallel()
		f := &config.File{}
		f.Put(sample("a"))
		updated := sample("a")
		updated.Account = "other"
		f.Put(updated)

		require.Equal(t, []config.Context{updated}, f.Contexts)
	})

	t.Run("Current returns the current context", func(t *testing.T) {
		t.Parallel()
		f := &config.File{CurrentContext: "a"}
		f.Put(sample("a"))

		got, err := f.Current()
		require.NoError(t, err)
		require.Equal(t, "a", got.Name)
	})

	t.Run("Current without a current context says how to log in", func(t *testing.T) {
		t.Parallel()
		_, err := (&config.File{}).Current()
		require.ErrorContains(t, err, "no current context; run: ctl login --account <account-id>")
	})

	t.Run("Remove clears the current context", func(t *testing.T) {
		t.Parallel()
		f := &config.File{CurrentContext: "a"}
		f.Put(sample("a"))
		f.Put(sample("b"))

		require.NoError(t, f.Remove("a"))
		require.Empty(t, f.CurrentContext)
		require.Len(t, f.Contexts, 1)

		require.NoError(t, f.Remove("b"))
		require.ErrorIs(t, f.Remove("b"), config.ErrNoContext)
	})

	t.Run("Remove keeps a different current context", func(t *testing.T) {
		t.Parallel()
		f := &config.File{CurrentContext: "b"}
		f.Put(sample("a"))
		f.Put(sample("b"))

		require.NoError(t, f.Remove("a"))
		require.Equal(t, "b", f.CurrentContext)
	})

	t.Run("Get wraps ErrNoContext", func(t *testing.T) {
		t.Parallel()
		_, err := (&config.File{}).Get("missing")
		require.ErrorIs(t, err, config.ErrNoContext)
		require.ErrorContains(t, err, "missing")
	})
}

func TestContextRoles(t *testing.T) {
	t.Parallel()

	t.Run("HasRole matches only the roles the context holds", func(t *testing.T) {
		t.Parallel()
		c := config.Context{Roles: []string{"ROLE_ADMIN", "ROLE_MEMBER"}}

		require.True(t, c.HasRole("ROLE_ADMIN"))
		require.False(t, c.HasRole("ROLE_GLOBAL_ADMIN"))
		require.False(t, config.Context{}.HasRole("ROLE_ADMIN"))
	})

	t.Run("roles round-trip through the file", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "ctl.yaml")
		c := sample("a")
		c.Roles = []string{"ROLE_GLOBAL_ADMIN"}

		require.NoError(t, config.Update(path, func(f *config.File) error {
			f.Put(c)
			return nil
		}))

		f, err := config.Load(path)
		require.NoError(t, err)
		got, err := f.Get("a")
		require.NoError(t, err)
		require.Equal(t, []string{"ROLE_GLOBAL_ADMIN"}, got.Roles)
	})
}
