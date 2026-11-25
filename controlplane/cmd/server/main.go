// Command controlplane runs the control plane API server: the one users call,
// with OIDC bearer tokens, to manage accounts and issue service accounts'
// first certificates. It never asks for client certificates, so it works
// behind any TLS-terminating proxy.
//
// It keeps its records in Postgres and refuses to start until the database
// has every migration it embeds. Apply them with the migrate subcommand
// (flags go before it):
//
//	controlplane [flags] migrate up      apply pending migrations
//	controlplane [flags] migrate status  exit non-zero if any are pending
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	crlog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

const (
	// databaseConnectTimeout bounds connecting to the database at startup.
	databaseConnectTimeout = 30 * time.Second

	// oidcHTTPTimeout bounds each OIDC discovery and key fetch, matching the
	// IssuerStore's default client.
	oidcHTTPTimeout = 10 * time.Second
)

func main() {
	os.Exit(run())
}

// run is main without os.Exit, so deferred cleanup (closing the database)
// runs on every path. It returns the process exit code.
func run() int {
	var (
		bindAddr     string
		healthAddr   string
		cfg          api.Config
		databaseURL  string
		oidcCAFile   string
		printVersion bool
	)

	flag.StringVar(&bindAddr, "bind-address", ":8443", "Address the gRPC server listens on.")
	flag.StringVar(&healthAddr, "health-bind-address", ":8081",
		"Address for unauthenticated plain HTTP health checks (/healthz, /readyz), for load balancers and kubelet "+
			"probes. Empty disables it.")
	flag.StringVar(&databaseURL, "database-url", os.Getenv("DATABASE_URL"),
		"Postgres connection URL for the control plane's records. Defaults to $DATABASE_URL; prefer the environment "+
			"variable, since flags show up in process listings. Required.")
	flag.StringVar(&cfg.CertFile, "tls-cert-file", "", "Server TLS certificate (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.KeyFile, "tls-key-file", "", "Server TLS private key (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.OIDCIssuersFile, "oidc-issuers-file", "",
		"YAML file of OpenID Connect issuers whose bearer tokens are accepted: a platform issuer for global admins and "+
			"one issuer per account. Reloaded periodically. Required.")
	flag.StringVar(&oidcCAFile, "oidc-ca-file", "",
		"Optional PEM bundle of extra root CAs, on top of the system roots, to trust when fetching OIDC issuers' discovery "+
			"documents and keys. For identity providers behind a private CA.")
	flag.StringVar(&cfg.DenylistFile, "denylist-file", "",
		"Optional file of identities to refuse certificates to, one per line: `account <account-id>` or "+
			"`service-account <account-id>/<name>` (the same file as the data plane's). Reloaded periodically.")
	flag.StringVar(&cfg.ServiceAccountCACertFile, "sa-issuing-ca-cert-file", "",
		"Optional issuing CA certificate (PEM) for signing service account certificates. Set with "+
			"--sa-issuing-ca-key-file to serve serviceaccounts.v1.ServiceAccountsService. Reloaded when it changes.")
	flag.StringVar(&cfg.ServiceAccountCAKeyFile, "sa-issuing-ca-key-file", "",
		"Private key (PEM) for --sa-issuing-ca-cert-file.")
	flag.DurationVar(&cfg.ServiceAccountCertLifetime, "sa-cert-lifetime", server.DefaultServiceAccountCertLifetime,
		"How long issued service account certificates are valid, capped at the issuing CA's expiry.")
	flag.DurationVar(&cfg.TrustReloadInterval, "trust-reload-interval", identity.DefaultTrustReloadInterval,
		"How often to re-read --oidc-issuers-file and --denylist-file.")
	flag.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", server.DefaultShutdownTimeout,
		"How long to wait for in-flight RPCs on shutdown before stopping forcefully.")
	flag.BoolVar(&printVersion, "version", false, "Print build information and exit.")

	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	if printVersion {
		fmt.Printf("tmprl-connector controlplane %s (commit %s, built %s)\n", build.Version, build.Commit, build.BuildTime)
		return 0
	}

	log := zap.New(zap.UseFlagOptions(&zapOpts))
	// The TLS and issuing CA certwatchers log through controller-runtime's
	// global logger. Unset, it drops their output (including failed reloads)
	// and prints a "SetLogger was never called" stack trace after 30s.
	crlog.SetLogger(log)
	cfg.Logger = log.WithName("grpc")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if databaseURL == "" {
		log.Error(errors.New("no database configured"), "set --database-url or $DATABASE_URL")
		return 1
	}
	connectCtx, cancel := context.WithTimeout(ctx, databaseConnectTimeout)
	st, err := store.Open(connectCtx, databaseURL)
	cancel()
	if err != nil {
		log.Error(err, "unable to open database")
		return 1
	}
	// Closed only after the server has stopped, so RPCs draining during a
	// graceful shutdown can still reach the database.
	defer st.Close()

	if flag.NArg() > 0 {
		if err := migrate(ctx, st, flag.Args()); err != nil {
			log.Error(err, "migrate failed")
			return 1
		}
		return 0
	}
	cfg.Store = st

	if oidcCAFile != "" {
		client, err := oidcHTTPClient(oidcCAFile)
		if err != nil {
			log.Error(err, "unable to load OIDC CA file", "path", oidcCAFile)
			return 1
		}
		cfg.OIDCHTTPClient = client
	}

	srv, err := api.NewServer(cfg)
	if err != nil {
		log.Error(err, "unable to create server")
		return 1
	}

	log.Info("starting server",
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	if err := server.ListenAndServe(ctx, srv, bindAddr, healthAddr, log); err != nil {
		log.Error(err, "server exited with error")
		return 1
	}
	log.Info("server stopped")
	return 0
}

// migrate runs the migrate subcommand in args ("migrate up" or "migrate
// status") against st, printing what it did.
func migrate(ctx context.Context, st *store.Store, args []string) error {
	if len(args) != 2 || args[0] != "migrate" {
		return fmt.Errorf("unknown command %q: want `migrate up` or `migrate status`", args)
	}

	switch args[1] {
	case "up":
		applied, err := st.Migrate(ctx)
		if err != nil {
			return err
		}
		for _, v := range applied {
			fmt.Printf("applied migration %d\n", v)
		}
		if len(applied) == 0 {
			fmt.Println("database schema is up to date")
		}
		return nil
	case "status":
		if err := st.CheckSchema(ctx); err != nil {
			return err
		}
		fmt.Println("database schema is up to date")
		return nil
	default:
		return fmt.Errorf("unknown migrate command %q: want `up` or `status`", args[1])
	}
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
