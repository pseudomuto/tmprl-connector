package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/go-logr/logr"
	"go.uber.org/fx"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

const (
	// healthReadHeaderTimeout bounds how long the health listener waits for
	// a request's headers, so a slow client can't hold a connection open.
	// It matches server.ListenAndServe's.
	healthReadHeaderTimeout = 5 * time.Second

	// dexDialTimeout bounds connecting to Dex's API and checking its version
	// at startup.
	dexDialTimeout = 10 * time.Second
)

// Module serves the control plane API in an fx app. It needs a
// *config.Config, a *store.Store, and a logr.Logger from the graph (app.Run
// provides all three), and provides the *server.Server and the *dex.Client
// it manages identity providers with. The Dex client is dialed, and Dex's
// version checked, when the graph is built, and closed when the app stops.
//
// The server starts listening, on Config.Listener.Addr for gRPC and
// Config.Health.Addr for health checks, when the app starts, so a port
// that's taken fails startup rather than failing later. When the app stops,
// the server drains gracefully (up to Config.ShutdownTimeout) and health
// checks keep answering, with /readyz reporting 503, until the drain ends.
// It stops before the store closes, since it depends on it. If the server
// fails while running, it logs why and shuts the app down with exit code 1.
var Module = fx.Module("api",
	fx.Provide(provideDex, provideServer),
	fx.Invoke(run),
)

type (
	// dexParams is what provideDex needs from the graph.
	dexParams struct {
		fx.In

		Lifecycle fx.Lifecycle
		Config    *config.Config
	}

	// serverParams is what provideServer needs from the graph.
	serverParams struct {
		fx.In

		Config *config.Config
		Store  *store.Store
		Dex    *dex.Client
		Logger logr.Logger
	}

	// runParams is what run needs from the graph.
	runParams struct {
		fx.In

		Lifecycle  fx.Lifecycle
		Shutdowner fx.Shutdowner
		Server     *server.Server
		Config     *config.Config
		Logger     logr.Logger
	}
)

// provideDex dials Dex's API from the config's dex block. Connectors may
// name the same in-cluster issuers the OIDC client may fetch from
// (oidc.allowedPrivateHosts).
func provideDex(p dexParams) (*dex.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dexDialTimeout)
	defer cancel()

	d := p.Config.Dex
	client, err := dex.Dial(ctx, dex.Config{
		Addr:                d.GRPCAddr,
		Issuer:              d.Issuer,
		CAFile:              d.CAFile,
		CertFile:            d.CertFile,
		KeyFile:             d.KeyFile,
		AllowedPrivateHosts: p.Config.OIDC.AllowedPrivateHosts,
		IgnoredConnectors:   d.IgnoredConnectors,
	})
	if err != nil {
		return nil, fmt.Errorf("connecting to Dex: %w", err)
	}

	p.Lifecycle.Append(fx.StopHook(client.Close))
	return client, nil
}

// provideServer builds the server from the loaded config, the store, and
// the Dex client. Users are verified against the registrations in Dex
// (Broker is left nil), for tokens from the dex block's issuer.
func provideServer(p serverParams) (*server.Server, error) {
	cfg := Config{
		Store:                   p.Store,
		Dex:                     p.Dex,
		CertFile:                p.Config.Listener.CertFile,
		KeyFile:                 p.Config.Listener.KeyFile,
		BrokerIssuer:            p.Config.Dex.Issuer,
		OIDCCAFile:              p.Config.OIDC.CAFile,
		OIDCAllowedPrivateHosts: p.Config.OIDC.AllowedPrivateHosts,
		DenylistFile:            p.Config.DenylistFile,
		TrustReloadInterval:     p.Config.TrustReloadInterval,
		Logger:                  p.Logger.WithName("grpc"),
		ShutdownTimeout:         p.Config.ShutdownTimeout,
	}

	if sa := p.Config.ServiceAccounts; sa != nil {
		cfg.ServiceAccountCACertFile = sa.CACert
		cfg.ServiceAccountCAKeyFile = sa.CAKey
		cfg.ServiceAccountCertLifetime = sa.CertLifetime
	}

	return NewServer(cfg)
}

// run serves the server for the app's lifetime; see Module.
func run(p runParams) {
	var (
		cancel context.CancelFunc
		health *http.Server
		done   = make(chan struct{})
	)

	p.Lifecycle.Append(fx.Hook{
		OnStart: func(context.Context) error {
			lis, err := net.Listen("tcp", p.Config.Listener.Addr)
			if err != nil {
				return fmt.Errorf("listening on %s: %w", p.Config.Listener.Addr, err)
			}

			healthLis, err := net.Listen("tcp", p.Config.Health.Addr)
			if err != nil {
				_ = lis.Close()
				return fmt.Errorf("listening for health checks on %s: %w", p.Config.Health.Addr, err)
			}

			health = &http.Server{Handler: p.Server.HealthHandler(), ReadHeaderTimeout: healthReadHeaderTimeout}
			go func() {
				if err := health.Serve(healthLis); err != nil && !errors.Is(err, http.ErrServerClosed) {
					p.Logger.Error(err, "health check server exited")
				}
			}()

			// Serve runs until cancel, not until the start hook's context
			// ends; that context only bounds startup.
			var ctx context.Context
			ctx, cancel = context.WithCancel(context.Background())
			go func() {
				defer close(done)
				if err := p.Server.Serve(ctx, lis); err != nil {
					p.Logger.Error(err, "API server failed")
					_ = p.Shutdowner.Shutdown(fx.ExitCode(1))
				}
			}()

			p.Logger.Info("serving gRPC", "address", lis.Addr().String())
			p.Logger.Info("serving health checks", "address", healthLis.Addr().String())
			return nil
		},
		OnStop: func(ctx context.Context) error {
			cancel()
			// Health checks stay up until the drain ends, so /readyz reports
			// 503 throughout it.
			defer func() { _ = health.Close() }()

			select {
			case <-done:
				return nil
			case <-ctx.Done():
				return fmt.Errorf("waiting for the API server to stop: %w", ctx.Err())
			}
		},
	})
}
