package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"go.uber.org/fx"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/authhttp"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

const (
	// healthReadHeaderTimeout bounds how long the health listener waits for
	// a request's headers, so a slow client can't hold a connection open.
	// It matches server.ListenAndServe's.
	healthReadHeaderTimeout = 5 * time.Second

	// authReadHeaderTimeout bounds how long the auth listener waits for a
	// request's headers.
	authReadHeaderTimeout = 5 * time.Second

	// authReadTimeout and authWriteTimeout bound a whole request and its
	// response on the auth listener, which is public and unauthenticated.
	authReadTimeout  = 30 * time.Second
	authWriteTimeout = 30 * time.Second

	// authIdleTimeout bounds how long an idle keep-alive connection stays
	// open on the auth listener.
	authIdleTimeout = 120 * time.Second

	// dexDialTimeout bounds connecting to Dex's API and checking its version
	// at startup.
	dexDialTimeout = 10 * time.Second
)

// Module serves the control plane API in an fx app. It needs a
// *config.Config, a *store.Store, and a logr.Logger from the graph (app.Run
// provides all three), and provides the *server.Server and the *dex.Client
// it manages identity providers with. The Dex client is dialed, and Dex's
// version checked, when the graph is built, and closed when the app stops.
// The server is also a Temporal client (Config.Temporal), used to end a
// deleted site's workflow and to start and nudge tasks' workflows; the
// client connects lazily, so Temporal needn't be up at startup, and closes
// when the app stops. The server never runs a worker. The task kinds' images
// come from Config.Tasks; one for a kind that doesn't exist fails startup.
//
// The server starts listening, on Config.Listener.Addr for gRPC and
// Config.Health.Addr for health checks, and Config.Auth.Listener.Addr for
// logins (see authhttp), when the app starts, so a port
// that's taken fails startup rather than failing later. When the app stops,
// the server drains gracefully (up to Config.ShutdownTimeout) and health
// checks keep answering, with /readyz reporting 503, until the drain ends.
// It stops before the store closes, since it depends on it. If the server
// fails while running, it logs why and shuts the app down with exit code 1.
var Module = fx.Module("api",
	fx.Provide(provideDex, provideWorkflows, provideServer),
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
		Sites  *sitewf.Client
		Tasks  *taskwf.Client
		Logger logr.Logger
	}

	// workflowsParams is what provideWorkflows needs from the graph.
	workflowsParams struct {
		fx.In

		Lifecycle fx.Lifecycle
		Config    *config.Config
		Logger    logr.Logger
	}

	// workflows is what provideWorkflows adds to the graph: clients for
	// site and task workflows, sharing one Temporal client.
	workflows struct {
		fx.Out

		Sites *sitewf.Client
		Tasks *taskwf.Client
	}

	// logWriter adapts a logr.Logger to the io.Writer a log.Logger wants,
	// for http.Server.ErrorLog.
	logWriter struct{ logger logr.Logger }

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

// Write logs p, trimmed of its trailing newline, as one message.
func (w logWriter) Write(p []byte) (int, error) {
	w.logger.Info(strings.TrimSpace(string(p)))
	return len(p), nil
}

// provideDex dials Dex's API from the config's dex block. Connectors may
// name the in-cluster issuers in oidc.allowedPrivateHosts, and only those:
// unlike the broker verifier's client, nothing is added for dex.webUrl.
func provideDex(p dexParams) (*dex.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dexDialTimeout)
	defer cancel()

	d := p.Config.Dex
	client, err := dex.Dial(ctx, dex.Config{
		Addr:                d.GRPCAddr,
		Issuer:              d.Issuer,
		WebURL:              d.WebURL,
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

// provideWorkflows creates the lazy Temporal client from the temporal block
// and wraps it for site and task workflows. The raw client stays out of the
// graph, so nothing else can start workflows through it.
func provideWorkflows(p workflowsParams) (workflows, error) {
	c, err := temporal.NewClient(p.Config.Temporal, p.Logger.WithName("temporal"))
	if err != nil {
		return workflows{}, fmt.Errorf("creating the Temporal client: %w", err)
	}

	p.Lifecycle.Append(fx.StopHook(c.Close))
	return workflows{Sites: sitewf.NewClient(c), Tasks: taskwf.NewClient(c)}, nil
}

// provideServer builds the server from the loaded config, the store, and
// the Dex client. Users are verified against the registrations in Dex
// (Broker is left nil), for tokens from the dex block's issuer. The task
// registry has the built-in kinds, with the tasks block's images.
func provideServer(p serverParams) (*server.Server, error) {
	registry, err := tasks.NewRegistry(p.Config.Tasks.Images, tasks.Builtin())
	if err != nil {
		return nil, fmt.Errorf("building the task registry from tasks.images: %w", err)
	}

	cfg := Config{
		Store:                   p.Store,
		Dex:                     p.Dex,
		SiteWorkflows:           p.Sites,
		Tasks:                   registry,
		TaskWorkflows:           p.Tasks,
		CertFile:                p.Config.Listener.CertFile,
		KeyFile:                 p.Config.Listener.KeyFile,
		BrokerIssuer:            p.Config.Dex.Issuer,
		BrokerKeysURL:           p.Config.Dex.WebURL + "/keys",
		OIDCCAFile:              p.Config.OIDC.CAFile,
		OIDCAllowedPrivateHosts: p.Config.OIDC.AllowedPrivateHosts,
		DenylistFile:            p.Config.DenylistFile,
		TrustReloadInterval:     p.Config.TrustReloadInterval,
		Logger:                  p.Logger.WithName("grpc"),
		ShutdownTimeout:         p.Config.ShutdownTimeout,
	}

	if ca := p.Config.IssuingCA; ca != nil {
		cfg.SiteCACertFile = ca.CACert
		cfg.SiteCAKeyFile = ca.CAKey
		cfg.SiteCertLifetime = ca.CertLifetime
	}

	return NewServer(cfg)
}

// run serves the server for the app's lifetime; see Module.
func run(p runParams) {
	var (
		cancel     context.CancelFunc
		cancelAuth context.CancelFunc
		health     *http.Server
		auth       *http.Server
		done       = make(chan struct{})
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

			authLis, err := net.Listen("tcp", p.Config.Auth.Listener.Addr)
			if err != nil {
				_ = lis.Close()
				_ = healthLis.Close()
				return fmt.Errorf("listening for logins on %s: %w", p.Config.Auth.Listener.Addr, err)
			}

			// Built once the ports are open: the certificate watcher holds
			// a file watcher that only its Start releases, so it must not
			// exist on any path that returns before starting it.
			var authCerts *certwatcher.CertWatcher
			auth, authCerts, err = newAuthServer(p.Config, p.Logger.WithName("auth"))
			if err != nil {
				_ = lis.Close()
				_ = healthLis.Close()
				_ = authLis.Close()
				return err
			}

			health = &http.Server{Handler: p.Server.HealthHandler(), ReadHeaderTimeout: healthReadHeaderTimeout}
			go func() {
				if err := health.Serve(healthLis); err != nil && !errors.Is(err, http.ErrServerClosed) {
					p.Logger.Error(err, "health check server exited")
				}
			}()

			// The certificate watcher reloads the auth pair for the app's
			// lifetime, not the start hook's.
			var authCtx context.Context
			authCtx, cancelAuth = context.WithCancel(context.Background())
			go func() {
				if err := authCerts.Start(authCtx); err != nil {
					p.Logger.Error(err, "auth certificate watcher failed")
					_ = p.Shutdowner.Shutdown(fx.ExitCode(1))
				}
			}()
			go func() {
				tlsLis := tls.NewListener(authLis, auth.TLSConfig)
				if err := auth.Serve(tlsLis); err != nil && !errors.Is(err, http.ErrServerClosed) {
					p.Logger.Error(err, "auth server failed")
					_ = p.Shutdowner.Shutdown(fx.ExitCode(1))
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
			p.Logger.Info("serving auth", "address", authLis.Addr().String())
			return nil
		},
		OnStop: func(ctx context.Context) error {
			cancel()
			// Health checks stay up until the drain ends, so /readyz reports
			// 503 throughout it.
			defer func() {
				_ = health.Close()
				_ = auth.Close()
				cancelAuth()
			}()

			select {
			case <-done:
				return nil
			case <-ctx.Done():
				return fmt.Errorf("waiting for the API server to stop: %w", ctx.Err())
			}
		},
	})
}

// newAuthServer builds the auth listener's HTTP server and the watcher that
// reloads its certificate; the caller starts the watcher and serves the
// server over a TLS listener using the server's TLSConfig. The handler is
// authhttp's, mounted directly rather than under a ServeMux, since a mux
// would clean or redirect paths before the handler's own canonical-path
// check. The certificate is the auth block's pair, or the API listener's.
func newAuthServer(cfg *config.Config, logger logr.Logger) (*http.Server, *certwatcher.CertWatcher, error) {
	dexURL, err := url.Parse(cfg.Dex.WebURL)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing dex.webUrl: %w", err)
	}

	pool, err := rootPool(cfg.OIDC.CAFile)
	if err != nil {
		return nil, nil, err
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	// Always dial Dex directly, like identity.NewOIDCHTTPClient: Dex is
	// in-cluster, and an environment proxy (HTTPS_PROXY) would see every
	// login's codes and tokens.
	transport.Proxy = nil

	handler, err := authhttp.NewHandler(authhttp.Config{
		DexURL:    dexURL,
		Transport: transport,
		Discovery: authhttp.Discovery{Issuer: cfg.Dex.Issuer, GRPCAddress: cfg.Auth.GRPCAddress},
		Logger:    logger,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("building the auth handler: %w", err)
	}

	certFile, keyFile := cfg.Auth.Listener.CertFile, cfg.Auth.Listener.KeyFile
	if certFile == "" || keyFile == "" {
		certFile, keyFile = cfg.Listener.CertFile, cfg.Listener.KeyFile
	}

	certs, err := certwatcher.New(certFile, keyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("loading the auth certificate: %w", err)
	}

	return &http.Server{
		Handler: handler,
		// TLS handshake failures from scanners are routine on a public
		// port, so they're logged at a low level rather than to stderr.
		ErrorLog:          log.New(logWriter{logger.V(1)}, "", 0),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: certs.GetCertificate},
		ReadHeaderTimeout: authReadHeaderTimeout,
		ReadTimeout:       authReadTimeout,
		WriteTimeout:      authWriteTimeout,
		IdleTimeout:       authIdleTimeout,
	}, certs, nil
}
