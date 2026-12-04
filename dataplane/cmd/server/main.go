// Command dataplane runs the data plane API server: the one each site's
// operator calls with the site's client certificate (over mTLS or as a signed
// assertion) to send heartbeats, report on its tasks, and renew its
// certificate. Heartbeats go to the site's Temporal workflow, which answers
// with the tasks to deliver, and reports go to each task's workflow; the
// control plane's worker runs both, and the data plane is only a Temporal
// client. It never accepts users' bearer tokens.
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

	"github.com/pseudomuto/tmprl-connector/dataplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

func main() {
	var (
		bindAddr     string
		healthAddr   string
		cfg          api.Config
		tc           temporal.Config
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
			"identity in tmprl://accounts/<account-id> and tmprl://sites/<id> URI SANs. Reloaded periodically. "+
			"Required.")
	flag.StringVar(&cfg.SiteAssertionAudience, "site-assertion-audience", "",
		"Optional audience (aud) for site assertions: JWTs a site signs with its certificate's "+
			"key and sends as a bearer token instead of using mTLS, e.g. behind a TLS-terminating proxy. Use a value "+
			"unique to this data plane, such as its public URL. When set, client certificates become optional at the "+
			"handshake.")
	flag.StringVar(&cfg.DenylistFile, "denylist-file", "",
		"Optional file of client certificates and identities to reject, one per line: SHA-256 fingerprints (a leaf or "+
			"an issuing CA), `account <account-id>`, or `site <account-id>/<id>`. Reloaded periodically.")
	flag.StringVar(&cfg.SiteCACertFile, "site-issuing-ca-cert-file", "",
		"Optional issuing CA certificate (PEM) for signing renewed site certificates. Set with "+
			"--site-issuing-ca-key-file to serve certificates.v1.CertificatesService. Reloaded when it changes.")
	flag.StringVar(&cfg.SiteCAKeyFile, "site-issuing-ca-key-file", "",
		"Private key (PEM) for --site-issuing-ca-cert-file.")
	flag.DurationVar(&cfg.SiteCertLifetime, "site-cert-lifetime", server.DefaultSiteCertLifetime,
		"How long renewed site certificates are valid, capped at the issuing CA's expiry.")
	flag.DurationVar(&cfg.TrustReloadInterval, "trust-reload-interval", identity.DefaultTrustReloadInterval,
		"How often to re-read --tls-client-ca-file and --denylist-file.")
	flag.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", server.DefaultShutdownTimeout,
		"How long to wait for in-flight RPCs on shutdown before stopping forcefully.")
	flag.Float64Var(&cfg.RateLimitPerSecond, "rate-limit-per-second", server.DefaultRateLimitPerSecond,
		"Requests per second each site may make, counted per replica. 0 disables rate limiting.")
	flag.IntVar(&cfg.RateLimitBurst, "rate-limit-burst", server.DefaultRateLimitBurst,
		"Requests a site may make at once before --rate-limit-per-second applies.")
	flag.StringVar(&tc.HostPort, "temporal-host-port", "",
		"Temporal frontend address (host:port), where heartbeats and task reports are sent. Required. Nothing connects until the first "+
			"heartbeat, so the data plane starts, and renews certificates, while Temporal is down.")
	flag.StringVar(&tc.Namespace, "temporal-namespace", "default", "Temporal namespace.")
	flag.BoolVar(&tc.TLS.Enabled, "temporal-tls", false, "Connect to Temporal over TLS.")
	flag.StringVar(&tc.TLS.CAFile, "temporal-ca-file", "", "CA bundle (PEM) to verify Temporal's certificate.")
	flag.StringVar(&tc.TLS.CertFile, "temporal-cert-file", "", "Client certificate (PEM) for mTLS to Temporal.")
	flag.StringVar(&tc.TLS.KeyFile, "temporal-key-file", "", "Private key (PEM) for --temporal-cert-file.")
	flag.StringVar(&tc.TLS.ServerName, "temporal-server-name", "", "Server name to verify Temporal's certificate against.")
	flag.StringVar(&tc.APIKeyFile, "temporal-api-key-file", "", "File holding a Temporal API key.")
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

	if err := tc.Validate(); err != nil {
		log.Error(err, "invalid Temporal configuration")
		os.Exit(1)
	}
	tclient, err := temporal.NewClient(tc, log.WithName("temporal"))
	if err != nil {
		log.Error(err, "unable to create Temporal client")
		os.Exit(1)
	}
	cfg.Heartbeats = sitewf.NewClient(tclient)
	cfg.Reports = taskwf.NewClient(tclient)

	srv, err := api.NewServer(cfg)
	if err != nil {
		log.Error(err, "unable to create server")
		tclient.Close()
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Info("starting server",
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	if err := server.ListenAndServe(ctx, srv, bindAddr, healthAddr, log); err != nil {
		log.Error(err, "server exited with error")
		tclient.Close()
		os.Exit(1)
	}
	tclient.Close()
	log.Info("server stopped")
}
