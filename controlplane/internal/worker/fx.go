package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"go.temporal.io/sdk/client"
	sdkworker "go.temporal.io/sdk/worker"
	"go.uber.org/fx"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/site"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/sweeper"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/task"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

const (
	// checkTimeout bounds each startup check: the schema, and Temporal.
	checkTimeout = 10 * time.Second

	// healthReadHeaderTimeout bounds how long the health listener waits for
	// a request's headers.
	healthReadHeaderTimeout = 5 * time.Second
)

// Module runs the Temporal worker in an fx app. It needs a *config.Worker, a
// *store.Store, and a logr.Logger from the graph (app.Run provides the
// logger and, through its Config and Store options, the rest), and provides a
// Temporal client, which is closed when the app stops.
//
// When the app starts it checks, in this order, that the database has every
// migration (so a worker never runs against an old schema), that Temporal
// answers, and then starts a worker on temporal.TaskQueue running the site,
// task, and sweeper workflows and their activities. Once the worker runs it
// starts the sweeper, and again every sweeper.Interval until the app stops,
// so a sweeper terminated or lost after startup comes back (a start is a
// no-op while one runs in the namespace); a failure is logged, not fatal.
// It serves /healthz (always 200) and /readyz (200 once the worker has
// started, 503 while stopping) on Config.Health.Addr.
// If the worker fails while running, it logs why and shuts the app down with
// exit code 1.
var Module = fx.Module("worker",
	fx.Provide(provideClient),
	fx.Invoke(run),
)

type (
	// clientParams is what provideClient needs from the graph.
	clientParams struct {
		fx.In

		Lifecycle fx.Lifecycle
		Config    *config.Worker
		Logger    logr.Logger
	}

	// runParams is what run needs from the graph.
	runParams struct {
		fx.In

		Lifecycle  fx.Lifecycle
		Shutdowner fx.Shutdowner
		Config     *config.Worker
		Store      *store.Store
		Client     client.Client
		Logger     logr.Logger
	}
)

// provideClient builds the lazy Temporal client and closes it when the app
// stops.
func provideClient(p clientParams) (client.Client, error) {
	c, err := temporal.NewClient(p.Config.Temporal, p.Logger.WithName("temporal"))
	if err != nil {
		return nil, err
	}

	p.Lifecycle.Append(fx.StopHook(c.Close))
	return c, nil
}

// run starts the checks, the worker, and the health listener; see Module.
func run(p runParams) {
	var (
		w      sdkworker.Worker
		health *http.Server
		ready  atomic.Bool

		// stopSweeper cancels the loop that keeps the sweeper running, and
		// sweeperDone is closed once it has returned.
		stopSweeper context.CancelFunc
		sweeperDone chan struct{}
	)

	p.Lifecycle.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			schemaCtx, cancel := context.WithTimeout(ctx, checkTimeout)
			err := p.Store.CheckSchema(schemaCtx)
			cancel()
			if err != nil {
				return fmt.Errorf("checking the database schema: %w", err)
			}

			healthCtx, cancel := context.WithTimeout(ctx, checkTimeout)
			_, err = p.Client.CheckHealth(healthCtx, &client.CheckHealthRequest{})
			cancel()
			if err != nil {
				return fmt.Errorf("checking Temporal at %s: %w", p.Config.Temporal.HostPort, err)
			}

			lis, err := net.Listen("tcp", p.Config.Health.Addr)
			if err != nil {
				return fmt.Errorf("listening for health checks on %s: %w", p.Config.Health.Addr, err)
			}

			w = sdkworker.New(p.Client, temporal.TaskQueue, sdkworker.Options{
				OnFatalError: func(err error) {
					p.Logger.Error(err, "Temporal worker failed")
					_ = p.Shutdowner.Shutdown(fx.ExitCode(1))
				},
			})
			site.Register(w, &site.Activities{Store: p.Store, Tasks: taskwf.NewClient(p.Client)})
			task.Register(w, &task.Activities{Store: p.Store})
			sweeper.Register(w, &sweeper.Activities{Store: p.Store, Tasks: taskwf.NewClient(p.Client)})
			if err := w.Start(); err != nil {
				_ = lis.Close()
				return fmt.Errorf("starting the Temporal worker: %w", err)
			}
			ready.Store(true)

			// The loop outlives OnStart's context, so it gets its own. A
			// failed start is only logged: failing the worker over it would
			// stop task workflows running too.
			var sweeperCtx context.Context
			sweeperCtx, stopSweeper = context.WithCancel(context.Background())
			sweeperDone = make(chan struct{})
			go func() {
				defer close(sweeperDone)
				sweeper.NewClient(p.Client).Run(sweeperCtx, sweeper.Interval, p.Logger)
			}()

			health = &http.Server{Handler: healthHandler(&ready), ReadHeaderTimeout: healthReadHeaderTimeout}
			go func() {
				if err := health.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
					p.Logger.Error(err, "health check server failed")
					_ = p.Shutdowner.Shutdown(fx.ExitCode(1))
				}
			}()

			p.Logger.Info("worker started", "taskQueue", temporal.TaskQueue)
			p.Logger.Info("serving health checks", "address", lis.Addr().String())
			return nil
		},
		OnStop: func(ctx context.Context) error {
			// Not ready first, so probes see 503 while the worker drains.
			ready.Store(false)
			if stopSweeper != nil {
				stopSweeper()
				// A start in flight returns once its context is canceled.
				select {
				case <-sweeperDone:
				case <-ctx.Done():
				}
			}
			if w != nil {
				w.Stop()
			}
			if health != nil {
				return health.Close()
			}
			return nil
		},
	})
}

// healthHandler answers /healthz with 200 always and /readyz with 200 while
// ready is set, 503 otherwise.
func healthHandler(ready *atomic.Bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/readyz", func(rw http.ResponseWriter, _ *http.Request) {
		if ready.Load() {
			rw.WriteHeader(http.StatusOK)
			return
		}
		rw.WriteHeader(http.StatusServiceUnavailable)
	})
	return mux
}
