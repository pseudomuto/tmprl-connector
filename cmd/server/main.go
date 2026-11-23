package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/internal/controlplane"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func main() {
	var (
		bindAddr     string
		cfg          controlplane.Config
		printVersion bool
	)

	flag.StringVar(&bindAddr, "bind-address", ":8443", "Address the gRPC server listens on.")
	flag.StringVar(&cfg.CertFile, "tls-cert-file", "", "Server TLS certificate (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.KeyFile, "tls-key-file", "", "Server TLS private key (PEM). Reloaded when it changes. Required.")
	flag.StringVar(&cfg.ClientCAFile, "tls-client-ca-file", "",
		"Root CA bundle (PEM) for client certificates. Clients must present leaf -> account intermediate -> root, with the "+
			"account in the intermediate's tmprl://accounts/<account-id> URI SAN. An intermediate that also has a "+
			"tmprl://roles/admin URI SAN makes its account an admin. Reloaded periodically. Required.")
	flag.StringVar(&cfg.DeniedIntermediatesFile, "denied-intermediates-file", "",
		"Optional file of SHA-256 fingerprints of account intermediates to reject, one per line. Reloaded periodically.")
	flag.DurationVar(&cfg.TrustReloadInterval, "trust-reload-interval", identity.DefaultTrustReloadInterval,
		"How often to re-read --tls-client-ca-file and --denied-intermediates-file.")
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
	cfg.Logger = log.WithName("grpc")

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

	log.Info("starting gRPC server",
		"address", lis.Addr().String(),
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	if err := srv.Serve(ctx, lis); err != nil {
		log.Error(err, "server exited with error")
		os.Exit(1)
	}
	log.Info("server stopped")
}
