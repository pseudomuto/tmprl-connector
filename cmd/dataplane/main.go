// Command dataplane runs the data plane API server: the one service accounts,
// such as the operator, call with their client certificates (over mTLS or as
// signed assertions) to register sites and renew their certificates. It never
// accepts users' bearer tokens.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	crlog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/internal/dataplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func main() {
	var (
		bindAddr     string
		healthAddr   string
		cfg          dataplane.Config
		printVersion bool
	)

	flag.StringVar(&bindAddr, "bind-address", ":9443", "Address the gRPC server listens on.")
	flag.StringVar(&healthAddr, "health-bind-address", ":9081",
		"Address for unauthenticated plain HTTP health checks (/healthz, /readyz), for load balancers and kubelet "+
			"probes. Empty disables it.")
	flag.StringVar(&cfg.CertFile, "tls-cert-file", "", "Server TLS certificate (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.KeyFile, "tls-key-file", "", "Server TLS private key (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.ClientCAFile, "tls-client-ca-file", "",
		"Root CA bundle (PEM) for client certificates. Clients must present leaf -> issuing CA -> root, with the leaf's "+
			"identity in tmprl://accounts/<account-id> and tmprl://service-accounts/<name> URI SANs. Reloaded periodically. "+
			"Required.")
	flag.StringVar(&cfg.ServiceAccountAssertionAudience, "sa-assertion-audience", "",
		"Optional audience (aud) for service account assertions: JWTs a service account signs with its certificate's "+
			"key and sends as a bearer token instead of using mTLS, e.g. behind a TLS-terminating proxy. Use a value "+
			"unique to this data plane, such as its public URL. When set, client certificates become optional at the "+
			"handshake.")
	flag.StringVar(&cfg.DenylistFile, "denylist-file", "",
		"Optional file of client certificates and identities to reject, one per line: SHA-256 fingerprints (a leaf or "+
			"an issuing CA), `account <account-id>`, or `service-account <account-id>/<name>`. Reloaded periodically.")
	flag.StringVar(&cfg.ServiceAccountCACertFile, "sa-issuing-ca-cert-file", "",
		"Optional issuing CA certificate (PEM) for signing renewed service account certificates. Set with "+
			"--sa-issuing-ca-key-file to serve certificates.v1.CertificatesService. Reloaded when it changes.")
	flag.StringVar(&cfg.ServiceAccountCAKeyFile, "sa-issuing-ca-key-file", "",
		"Private key (PEM) for --sa-issuing-ca-cert-file.")
	flag.DurationVar(&cfg.ServiceAccountCertLifetime, "sa-cert-lifetime", apiserver.DefaultServiceAccountCertLifetime,
		"How long renewed service account certificates are valid, capped at the issuing CA's expiry.")
	flag.DurationVar(&cfg.TrustReloadInterval, "trust-reload-interval", identity.DefaultTrustReloadInterval,
		"How often to re-read --tls-client-ca-file and --denylist-file.")
	flag.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", apiserver.DefaultShutdownTimeout,
		"How long to wait for in-flight RPCs on shutdown before stopping forcefully.")
	flag.BoolVar(&printVersion, "version", false, "Print build information and exit.")

	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()

	if printVersion {
		fmt.Printf("tmprl-connector dataplane %s (commit %s, built %s)\n", build.Version, build.Commit, build.BuildTime)
		return
	}

	log := zap.New(zap.UseFlagOptions(&zapOpts))
	// The TLS and issuing CA certwatchers log through controller-runtime's
	// global logger. Unset, it drops their output (including failed reloads)
	// and prints a "SetLogger was never called" stack trace after 30s.
	crlog.SetLogger(log)
	cfg.Logger = log.WithName("grpc")

	srv, err := dataplane.NewServer(cfg)
	if err != nil {
		log.Error(err, "unable to create server")
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Info("starting server",
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	if err := apiserver.ListenAndServe(ctx, srv, bindAddr, healthAddr, log); err != nil {
		log.Error(err, "server exited with error")
		os.Exit(1)
	}
	log.Info("server stopped")
}
