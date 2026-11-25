// Package app runs the control plane as an fx application: it assembles the
// dependency graph from Options, starts it, and stops it when the caller's
// context ends or a component shuts the app down.
//
// Unlike fx.App.Run, Run never exits the process or listens for signals
// itself. Callers decide when to stop (main cancels the context on SIGINT or
// SIGTERM) and get start and stop failures back as errors.
package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"github.com/pseudomuto/go/validate"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
)

// stopTimeout bounds stopping the app, including draining in-flight work.
// The pod's termination grace period must be longer, or the kubelet kills the
// process before the stop hooks finish.
const stopTimeout = 30 * time.Second

type (
	// Options configures Run. Every field is required.
	Options struct {
		// Context controls the app's lifetime: Run stops the app once it's
		// done. It's also provided to the graph as a context.Context.
		Context context.Context

		// Config adds the control plane's *config.Config to the graph,
		// normally config.FromFile.
		Config fx.Option

		// Logger receives the app's start and stop failures. It's also
		// provided to the graph as a logr.Logger.
		Logger logr.Logger

		// Store adds the control plane's *store.Store to the graph, normally
		// store.Module.
		Store fx.Option
	}

	// eventLogger reports fx's lifecycle events through a logr.Logger. It
	// only logs failures; fx's routine events (each provide, invoke, and
	// hook) would drown out the server's own logs.
	eventLogger struct {
		log logr.Logger
	}
)

// Run builds the app from opts plus overrides, starts it, and blocks until
// opts.Context is done or a component calls fx.Shutdowner.Shutdown. It then
// stops the app, giving stop hooks up to 30 seconds and a context that
// isn't cancelled, and returns nil after a clean stop. A shutdown with a
// non-zero fx.ExitCode (a component that failed while running) still stops
// the app, then returns an error naming the code.
//
// A shutdown requested while the app is still starting doesn't cut startup
// short: the app finishes starting (bounded by fx's start timeout) and then
// stops as usual.
//
// Run returns an error, without starting anything, if opts is invalid or the
// graph can't be built (a missing dependency, say). It also returns an error
// if a start hook fails, after stopping whatever had started, or if a stop
// hook fails. overrides are added to the graph as they are: the server's own
// components, or fakes for tests via fx.Replace and fx.Decorate.
func Run(opts Options, overrides ...fx.Option) error {
	if err := opts.Validate(); err != nil {
		return err
	}

	app := fx.New(
		opts.Config,
		opts.Store,
		fx.Supply(fx.Annotate(opts.Context, fx.As(new(context.Context)))),
		fx.Provide(func() logr.Logger { return opts.Logger }),
		fx.StopTimeout(stopTimeout),
		fx.WithLogger(func(l logr.Logger) fxevent.Logger { return &eventLogger{log: l} }),
		fx.Options(overrides...),
	)

	if err := app.Err(); err != nil {
		return err
	}

	// A shutdown requested mid-start doesn't cut it short: startup finishes
	// (bounded by its timeout) and the app then stops cleanly below. fx would
	// otherwise abort and roll back with the cancelled context.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(opts.Context), app.StartTimeout())
	defer cancel()
	if err := app.Start(ctx); err != nil {
		return fmt.Errorf("starting: %w", err)
	}

	// A component that fails while running shuts the app down with a
	// non-zero exit code, which Run reports once the app has stopped.
	var exitCode int
	select {
	case <-opts.Context.Done():
	case sig := <-app.Wait():
		exitCode = sig.ExitCode
	}

	// opts.Context is usually done by now (that's why we're stopping), so
	// stop hooks get the stop timeout without its cancellation.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(opts.Context), app.StopTimeout())
	defer cancel()
	var errs []error
	if err := app.Stop(ctx); err != nil {
		errs = append(errs, fmt.Errorf("stopping: %w", err))
	}
	if exitCode != 0 {
		errs = append(errs, fmt.Errorf("shut down with exit code %d", exitCode))
	}

	return errors.Join(errs...)
}

// Validate reports any missing Options field.
func (o *Options) Validate() error {
	return validate.Validate("options",
		validate.Field("Context", o.Context, validate.Required[context.Context]()),
		validate.Field("Config", o.Config, validate.Required[fx.Option]()),
		validate.Field("Logger", o.Logger, validate.Required[logr.Logger]()),
		validate.Field("Store", o.Store, validate.Required[fx.Option]()),
	)
}

// LogEvent logs failed starts and stops, ignoring every other event.
func (l *eventLogger) LogEvent(e fxevent.Event) {
	switch e := e.(type) {
	case *fxevent.Started:
		if e.Err != nil {
			l.log.Error(e.Err, "Failed to start")
		}
	case *fxevent.Stopped:
		if e.Err != nil {
			l.log.Error(e.Err, "Failed to stop cleanly")
		}
	}
}
