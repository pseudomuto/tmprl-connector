// Command controlplane runs the control plane API server: the one users call,
// with OIDC bearer tokens, to manage accounts and issue service accounts'
// first certificates. It never asks for client certificates, so it works
// behind any TLS-terminating proxy.
//
// The server reads its settings from a YAML file (see the config package for
// the keys), and stops gracefully on SIGINT or SIGTERM:
//
//	controlplane --config /etc/tmprl/config.yaml
//
// It keeps its records in Postgres and refuses to start until the database
// has every migration it embeds. Apply them with the migrate subcommand, which
// only needs the database URL, not the config file (flags go before it):
//
//	controlplane [flags] migrate up      apply pending migrations
//	controlplane [flags] migrate status  exit non-zero if any are pending
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	crlog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/app"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/build"
)

// databaseConnectTimeout bounds connecting to the database for the migrate
// subcommand.
const databaseConnectTimeout = 30 * time.Second

func main() {
	os.Exit(run())
}

// run is main without os.Exit, so deferred cleanup runs on every path. It
// returns the process exit code.
func run() int {
	var (
		configFile   string
		databaseURL  string
		printVersion bool
	)

	flag.StringVar(&configFile, "config", "",
		"YAML file of the server's settings (listeners, TLS, OIDC issuers, denylist, service account CA, ...). "+
			"Required to serve.")
	flag.StringVar(&databaseURL, "database-url", os.Getenv("DATABASE_URL"),
		"Postgres connection URL for the migrate subcommand. Defaults to $DATABASE_URL; prefer the environment "+
			"variable, since flags show up in process listings. The server reads databaseUrl from --config instead, "+
			"falling back to $DATABASE_URL.")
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if flag.NArg() > 0 {
		return runMigrate(ctx, databaseURL, flag.Args(), log)
	}

	if configFile == "" {
		log.Error(errors.New("no config file"), "set --config")
		return 1
	}

	log.Info("starting server",
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)
	err := app.Run(app.Options{
		Context: ctx,
		Config:  config.FromFile(configFile),
		Logger:  log,
		Store:   store.Module,
	}, api.Module)
	if err != nil {
		log.Error(err, "server exited with error")
		return 1
	}

	log.Info("server stopped")
	return 0
}

// runMigrate opens the database at databaseURL and runs the migrate
// subcommand in args, returning the process exit code.
func runMigrate(ctx context.Context, databaseURL string, args []string, log logr.Logger) int {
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
	defer st.Close()

	if err := migrate(ctx, st, args); err != nil {
		log.Error(err, "migrate failed")
		return 1
	}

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
