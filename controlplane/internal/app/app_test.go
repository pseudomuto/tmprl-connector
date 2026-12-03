package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/app"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

func TestOptionsValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    func(app.Options) app.Options
		wantErr string // empty when the options are valid
	}{
		{
			name: "complete options are valid",
			opts: func(o app.Options) app.Options { return o },
		},
		{
			name: "the config's own fx option is accepted",
			opts: func(o app.Options) app.Options {
				o.Config = config.FromFile("unused.yaml")
				return o
			},
		},
		{
			name: "the store's own fx option is accepted",
			opts: func(o app.Options) app.Options {
				o.Store = store.Module
				return o
			},
		},
		{
			name:    "a context is required",
			opts:    func(o app.Options) app.Options { o.Context = nil; return o },
			wantErr: "Context",
		},
		{
			name:    "a logger is required",
			opts:    func(o app.Options) app.Options { o.Logger = logr.Logger{}; return o },
			wantErr: "Logger",
		},
		{
			name:    "a config is required",
			opts:    func(o app.Options) app.Options { o.Config = nil; return o },
			wantErr: "Config",
		},
		{
			name:    "a store is required",
			opts:    func(o app.Options) app.Options { o.Store = nil; return o },
			wantErr: "Store",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := tt.opts(validOptions(t))
			err := opts.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestRunStopsWhenTheContextIsDone(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	opts := validOptions(t)
	opts.Context = ctx

	started := make(chan struct{})
	stopped := false
	errs := run(opts, fx.Invoke(func(lc fx.Lifecycle) {
		lc.Append(fx.StartStopHook(
			func() { close(started) },
			func() { stopped = true },
		))
	}))

	<-started
	cancel()

	require.NoError(t, wait(t, errs))
	require.True(t, stopped, "Run returned without running stop hooks")
}

func TestRunGivesStopHooksALiveContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	opts := validOptions(t)
	opts.Context = ctx

	started := make(chan struct{})
	var stopCtxErr error
	errs := run(opts, fx.Invoke(func(lc fx.Lifecycle) {
		lc.Append(fx.Hook{
			OnStart: func(context.Context) error { close(started); return nil },
			OnStop: func(ctx context.Context) error {
				stopCtxErr = ctx.Err()
				return nil
			},
		})
	}))

	<-started
	cancel()

	require.NoError(t, wait(t, errs))
	require.NoError(t, stopCtxErr, "stop hooks got Run's cancelled context")
}

func TestRunFinishesStartingBeforeAnEarlyShutdown(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	opts := validOptions(t)
	opts.Context = ctx

	// The shutdown arrives mid-start: the first hook requests it, so the
	// second still has to run before the app stops.
	var secondStarted bool
	var stopCtxErr error
	errs := run(opts, fx.Invoke(func(lc fx.Lifecycle) {
		lc.Append(fx.StartHook(cancel))
		lc.Append(fx.Hook{
			OnStart: func(context.Context) error { secondStarted = true; return nil },
			OnStop: func(ctx context.Context) error {
				stopCtxErr = ctx.Err()
				return nil
			},
		})
	}))

	require.NoError(t, wait(t, errs))
	require.True(t, secondStarted, "startup was cut short")
	require.NoError(t, stopCtxErr, "stop hooks got a cancelled context")
}

func TestRunReturnsStartFailures(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	opts := validOptions(t)
	logs := captureLogs(&opts)

	errs := run(opts, fx.Invoke(func(lc fx.Lifecycle) {
		lc.Append(fx.StartHook(func() error { return boom }))
	}))

	require.ErrorIs(t, wait(t, errs), boom)
	require.True(t, logs.contains("Failed to start"), "logs: %v", logs.lines())
}

func TestRunReturnsStopFailures(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	boom := errors.New("boom")
	opts := validOptions(t)
	opts.Context = ctx
	logs := captureLogs(&opts)

	errs := run(opts, fx.Invoke(func(lc fx.Lifecycle) {
		lc.Append(fx.Hook{
			OnStart: func(context.Context) error { cancel(); return nil },
			OnStop:  func(context.Context) error { return boom },
		})
	}))

	require.ErrorIs(t, wait(t, errs), boom)
	require.True(t, logs.contains("Failed to stop cleanly"), "logs: %v", logs.lines())
}

func TestRunReturnsGraphErrorsWithoutStarting(t *testing.T) {
	t.Parallel()

	type missing struct{}
	started := false
	err := app.Run(validOptions(t),
		fx.Invoke(func(lc fx.Lifecycle) {
			lc.Append(fx.StartHook(func() { started = true }))
		}),
		fx.Invoke(func(missing) {}),
	)

	require.ErrorContains(t, err, "missing type")
	require.False(t, started)
}

func TestRunStopsWhenTheAppShutsItselfDown(t *testing.T) {
	t.Parallel()

	stopped := false
	errs := run(validOptions(t), fx.Invoke(func(lc fx.Lifecycle, sd fx.Shutdowner) {
		lc.Append(fx.StartStopHook(
			// After start, like a component that hits a fatal error.
			func() { go func() { _ = sd.Shutdown() }() },
			func() { stopped = true },
		))
	}))

	require.NoError(t, wait(t, errs))
	require.True(t, stopped, "Run returned without running stop hooks")
}

func TestRunReturnsAnErrorWhenTheAppShutsDownWithAnExitCode(t *testing.T) {
	t.Parallel()

	// Like a server that fails while running and asks the app to exit 1.
	stopped := false
	errs := run(validOptions(t), fx.Invoke(func(lc fx.Lifecycle, sd fx.Shutdowner) {
		lc.Append(fx.StartStopHook(
			func() { go func() { _ = sd.Shutdown(fx.ExitCode(1)) }() },
			func() { stopped = true },
		))
	}))

	require.ErrorContains(t, wait(t, errs), "exit code 1")
	require.True(t, stopped, "Run returned without running stop hooks")
}

func TestRunProvidesTheContextAndLogger(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	opts := validOptions(t)
	opts.Context = ctx

	var (
		gotCtx    context.Context
		gotLogger logr.Logger
	)
	errs := run(opts, fx.Invoke(func(lc fx.Lifecycle, c context.Context, l logr.Logger) {
		gotCtx, gotLogger = c, l
		lc.Append(fx.StartHook(cancel))
	}))

	require.NoError(t, wait(t, errs))
	require.Equal(t, ctx, gotCtx)
	require.Equal(t, opts.Logger, gotLogger)
}

func TestRunProvidesTheConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	// The dex block is required and its files must exist, though nothing
	// here dials Dex, so placeholders do.
	file := func(name string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
		return p
	}
	doc := "addr: :8443\ndatabaseUrl: postgres://x\n" +
		"temporal:\n  hostPort: temporal.tmprl-system.svc:7233\n  namespace: tmprl\n" +
		"auth:\n  addr: :8444\n  publicUrl: https://cp.example.com\n  grpcAddress: cp.example.com:443\n" +
		"dex:\n  issuer: https://cp.example.com/auth\n  webUrl: https://dex.tmprl-system.svc:5554/auth\n  grpcAddr: dex.tmprl-system.svc:5557\n" +
		"  caFile: " + file("dex-ca.pem") + "\n  certFile: " + file("dex.crt") + "\n  keyFile: " + file("dex.key") + "\n"
	require.NoError(t, os.WriteFile(path, []byte(doc), 0o600))

	ctx, cancel := context.WithCancel(t.Context())
	opts := validOptions(t)
	opts.Context = ctx
	opts.Config = config.FromFile(path)

	var got *config.Config
	errs := run(opts, fx.Invoke(func(lc fx.Lifecycle, c *config.Config) {
		got = c
		lc.Append(fx.StartHook(cancel))
	}))

	require.NoError(t, wait(t, errs))
	require.Equal(t, "postgres://x", got.DatabaseURL)
}

// run calls app.Run in the background and returns its result.
func run(opts app.Options, overrides ...fx.Option) <-chan error {
	errs := make(chan error, 1)
	go func() { errs <- app.Run(opts, overrides...) }()

	return errs
}

// wait returns Run's result, failing t if it doesn't return in time.
func wait(t *testing.T, errs <-chan error) error {
	t.Helper()

	select {
	case err := <-errs:
		return err
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Run didn't return")
		return nil
	}
}

// validOptions returns options that pass validation, with empty config and
// store options so nothing reads a file or connects to a database.
func validOptions(t *testing.T) app.Options {
	t.Helper()

	return app.Options{
		Context: context.Background(),
		Config:  fx.Options(),
		Logger:  testr.New(t),
		Store:   fx.Options(),
	}
}

// logLines collects log lines for assertions. It's safe for concurrent use.
type logLines struct {
	mu  sync.Mutex
	all []string
}

// captureLogs points opts' logger at a new logLines.
func captureLogs(opts *app.Options) *logLines {
	l := &logLines{}
	opts.Logger = funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.all = append(l.all, args)
	}, funcr.Options{})

	return l
}

func (l *logLines) contains(substr string) bool {
	return slices.ContainsFunc(l.lines(), func(line string) bool {
		return strings.Contains(line, substr)
	})
}

func (l *logLines) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.all...)
}
