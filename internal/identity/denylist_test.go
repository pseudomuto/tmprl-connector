package identity_test

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestNewDenylist(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tests := []struct {
		name       string
		file       string
		wantErr    string
		wantDenied bool
	}{
		{name: "no file denies nothing", file: ""},
		{
			name:       "a valid file is loaded",
			file:       writeTestFile(t, dir, "valid.txt", "site acmeco/svc\n"),
			wantDenied: true,
		},
		{name: "a missing file is an error", file: filepath.Join(dir, "missing.txt"), wantErr: "reading denylist"},
		{
			name:    "a malformed file is an error",
			file:    writeTestFile(t, dir, "bad.txt", "not a fingerprint\n"),
			wantErr: "parsing denylist",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d, err := identity.NewDenylist(tt.file, testr.New(t))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantDenied, d.IsDenied("acmeco", "svc"))
		})
	}
}

func TestDenylistRun(t *testing.T) {
	t.Parallel()

	// Each case runs in a synctest bubble, so Run's ticker uses a fake clock.
	start := func(t *testing.T, contents string) (*identity.Denylist, string, *logRecorder) {
		t.Helper()

		file := writeTestFile(t, t.TempDir(), "denied.txt", contents)
		logs := &logRecorder{}
		d, err := identity.NewDenylist(file, logs.logger())
		require.NoError(t, err)
		go d.Run(t.Context(), reloadInterval)
		synctest.Wait()
		return d, file, logs
	}
	tick := func() {
		time.Sleep(reloadInterval)
		synctest.Wait()
	}

	t.Run("an edit is applied and logged", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			d, file, logs := start(t, "")
			writeTestFile(t, filepath.Dir(file), "denied.txt", "account acmeco\n")
			tick()

			require.True(t, d.IsDenied("acmeco", "svc"))
			require.Equal(t, 1, logs.count("reloaded denylist"))
		})
	})

	t.Run("a corrupt denylist keeps the previous denylist", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			d, file, logs := start(t, "account acmeco\n")
			writeTestFile(t, filepath.Dir(file), "denied.txt", "not a fingerprint\n")
			tick()
			tick()

			require.True(t, d.IsDenied("acmeco", "svc"))
			require.Equal(t, 1, logs.count("parsing denylist"), "a persistent failure is logged once")
		})
	})

	t.Run("an old service-account entry keeps the previous denylist", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			d, file, logs := start(t, "site acmeco/svc\n")
			writeTestFile(t, filepath.Dir(file), "denied.txt", "service-account acmeco/svc\naccount globex\n")
			tick()

			require.True(t, d.IsDenied("acmeco", "svc"))
			require.False(t, d.IsDenied("globex", "svc"), "the rejected file must not be applied")
			require.Equal(t, 1, logs.count("parsing denylist"))
		})
	})

	t.Run("stops when the context is canceled", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			d, err := identity.NewDenylist("", testr.New(t))
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				d.Run(ctx, reloadInterval)
			}()

			cancel()
			synctest.Wait()

			select {
			case <-done:
			default:
				require.FailNow(t, "Run should return once ctx is canceled")
			}
		})
	})
}
