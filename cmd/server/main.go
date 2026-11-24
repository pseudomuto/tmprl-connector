package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	crlog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// oidcHTTPTimeout bounds each OIDC discovery and key fetch, matching the
	// IssuerStore's default client.
	oidcHTTPTimeout = 10 * time.Second

	// healthReadHeaderTimeout bounds how long the health listener waits for a
	// request's headers, so a slow client can't hold a connection open.
	healthReadHeaderTimeout = 5 * time.Second
)

func main() {
	var (
		bindAddr     string
		healthAddr   string
		cfg          controlplane.Config
		oidcCAFile   string
		printVersion bool
	)

	flag.StringVar(&bindAddr, "bind-address", ":8443", "Address the gRPC server listens on.")
	flag.StringVar(&healthAddr, "health-bind-address", ":8081",
		"Address for unauthenticated plain HTTP health checks (/healthz, /readyz), for load balancers and kubelet "+
			"probes. Empty disables it.")
	flag.StringVar(&cfg.CertFile, "tls-cert-file", "", "Server TLS certificate (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.KeyFile, "tls-key-file", "", "Server TLS private key (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.ClientCAFile, "tls-client-ca-file", "",
		"Root CA bundle (PEM) for client certificates. Clients must present leaf -> issuing CA -> root, with the leaf's "+
			"identity in tmprl://accounts/<account-id> and tmprl://service-accounts/<name> URI SANs. Reloaded periodically. "+
			"Required.")
	flag.StringVar(&cfg.OIDCIssuersFile, "oidc-issuers-file", "",
		"Optional YAML file of OpenID Connect issuers whose bearer tokens are accepted alongside client certificates: "+
			"a platform issuer for global admins and one issuer per account. When set, client certificates become "+
			"optional. Reloaded periodically.")
	flag.StringVar(&cfg.ServiceAccountAssertionAudience, "sa-assertion-audience", "",
		"Optional audience (aud) for service account assertions: JWTs a service account signs with its certificate's "+
			"key and sends as a bearer token instead of using mTLS, e.g. behind a TLS-terminating proxy. Use a value "+
			"unique to this control plane, such as its public URL. When set, client certificates become optional.")
	flag.StringVar(&oidcCAFile, "oidc-ca-file", "",
		"Optional PEM bundle of extra root CAs, on top of the system roots, to trust when fetching OIDC issuers' discovery "+
			"documents and keys. For identity providers behind a private CA.")
	flag.StringVar(&cfg.DenylistFile, "denylist-file", "",
		"Optional file of client certificates and identities to reject, one per line: SHA-256 fingerprints (a leaf or "+
			"an issuing CA), `account <account-id>`, or `service-account <account-id>/<name>`. Reloaded periodically.")
	flag.StringVar(&cfg.ServiceAccountCACertFile, "sa-issuing-ca-cert-file", "",
		"Optional issuing CA certificate (PEM) for signing service account certificates. Set with "+
			"--sa-issuing-ca-key-file to serve serviceaccounts.v1.ServiceAccountsService. Reloaded when it changes.")
	flag.StringVar(&cfg.ServiceAccountCAKeyFile, "sa-issuing-ca-key-file", "",
		"Private key (PEM) for --sa-issuing-ca-cert-file.")
	flag.DurationVar(&cfg.ServiceAccountCertLifetime, "sa-cert-lifetime", controlplane.DefaultServiceAccountCertLifetime,
		"How long issued service account certificates are valid, capped at the issuing CA's expiry.")
	flag.DurationVar(&cfg.TrustReloadInterval, "trust-reload-interval", identity.DefaultTrustReloadInterval,
		"How often to re-read --tls-client-ca-file, --denylist-file, and --oidc-issuers-file.")
	flag.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", controlplane.DefaultShutdownTimeout,
		"How long to wait for in-flight RPCs on shutdown before stopping forcefully.")
	flag.BoolVar(&printVersion, "version", false, "Print build information and exit.")

	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	if printVersion {
		fmt.Printf("tmprl-connector server %s (commit %s, built %s)\n", build.Version, build.Commit, build.BuildTime)
		return
	}

	log := zap.New(zap.UseFlagOptions(&zapOpts))
	// The TLS and issuing CA certwatchers log through controller-runtime's
	// global logger. Unset, it drops their output (including failed reloads)
	// and prints a "SetLogger was never called" stack trace after 30s.
	crlog.SetLogger(log)
	cfg.Logger = log.WithName("grpc")

	if oidcCAFile != "" {
		client, err := oidcHTTPClient(oidcCAFile)
		if err != nil {
			log.Error(err, "unable to load OIDC CA file", "path", oidcCAFile)
			os.Exit(1)
		}
		cfg.OIDCHTTPClient = client
	}

	srv, err := controlplane.NewServer(cfg)
	if err != nil {
		log.Error(err, "unable to create server")
		os.Exit(1)
	}

	lis, err := net.Listen("tcp", bindAddr)
	if err != nil {
		log.Error(err, "unable to listen", "address", bindAddr)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var health *http.Server
	if healthAddr != "" {
		healthLis, err := net.Listen("tcp", healthAddr)
		if err != nil {
			log.Error(err, "unable to listen for health checks", "address", healthAddr)
			os.Exit(1)
		}
		health = &http.Server{Handler: srv.HealthHandler(), ReadHeaderTimeout: healthReadHeaderTimeout}
		go func() {
			if err := health.Serve(healthLis); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error(err, "health check server exited")
			}
		}()
		log.Info("serving health checks", "address", healthLis.Addr().String())
	}

	log.Info("starting gRPC server",
		"address", lis.Addr().String(),
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	// Serve returns only after a graceful stop, so /readyz reports 503 for the
	// whole drain before the health server goes away.
	err = srv.Serve(ctx, lis)
	if health != nil {
		_ = health.Close()
	}
	if err != nil {
		log.Error(err, "server exited with error")
		os.Exit(1)
	}
	log.Info("server stopped")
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
