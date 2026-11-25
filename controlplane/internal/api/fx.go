package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/go-logr/logr"
	"go.uber.org/fx"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

const (
	// healthReadHeaderTimeout bounds how long the health listener waits for
	// a request's headers, so a slow client can't hold a connection open.
	// It matches server.ListenAndServe's.
	healthReadHeaderTimeout = 5 * time.Second

	// oidcHTTPTimeout bounds each OIDC discovery and key fetch, matching the
	// IssuerStore's default client.
	oidcHTTPTimeout = 10 * time.Second
)

// Module serves the control plane API in an fx app. It needs a
// *config.Config, a *store.Store, and a logr.Logger from the graph (app.Run
// provides all three), and provides the *server.Server.
//
// The server starts listening, on Config.Listener.Addr for gRPC and
// Config.Health.Addr for health checks, when the app starts, so a port
// that's taken fails startup rather than failing later. When the app stops,
// the server drains gracefully (up to Config.ShutdownTimeout) and health
// checks keep answering, with /readyz reporting 503, until the drain ends.
// It stops before the store closes, since it depends on it. If the server
// fails while running, it logs why and shuts the app down with exit code 1.
var Module = fx.Module("api",
	fx.Provide(provideServer),
	fx.Invoke(run),
)

type (
	// serverParams is what provideServer needs from the graph.
	serverParams struct {
		fx.In

		Config *config.Config
		Store  *store.Store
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

// provideServer builds the server from the loaded config and the store.
func provideServer(p serverParams) (*server.Server, error) {
	cfg := Config{
		Store:               p.Store,
		CertFile:            p.Config.Listener.CertFile,
		KeyFile:             p.Config.Listener.KeyFile,
		OIDCIssuersFile:     p.Config.OIDC.IssuersFile,
		DenylistFile:        p.Config.DenylistFile,
		TrustReloadInterval: p.Config.TrustReloadInterval,
		Logger:              p.Logger.WithName("grpc"),
		ShutdownTimeout:     p.Config.ShutdownTimeout,
	}

	if p.Config.OIDC.CAFile != "" {
		client, err := oidcHTTPClient(p.Config.OIDC.CAFile)
		if err != nil {
			return nil, err
		}
		cfg.OIDCHTTPClient = client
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

// oidcHTTPClient returns an HTTP client for OIDC discovery and key fetches
// that trusts the system roots plus the CAs in caFile.
func oidcHTTPClient(caFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("reading OIDC CA file: %w", err)
	}

	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("loading system root CAs: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no PEM certificates found in OIDC CA file %s", caFile)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	return &http.Client{Transport: transport, Timeout: oidcHTTPTimeout}, nil
}
