// Command controlplane runs the control plane API server: the one users call,
// with ID tokens from the Dex broker, to manage accounts and their identity
// providers and issue sites' first certificates. It never asks for
// client certificates, so it works behind any TLS-terminating proxy.
//
// The serve command reads its settings from a YAML file (see the config
// package for the keys), and stops gracefully on SIGINT or SIGTERM:
//
//	controlplane serve --config /etc/tmprl/config.yaml
//
// It keeps its records in Postgres and refuses to start until the database
// has every migration it embeds. Apply them with the migrate command, which
// only needs the database URL, not the config file. Flags that apply to every
// command (logging, --database-url) go before the command name:
//
//	controlplane [flags] migrate up      apply pending migrations
//	controlplane [flags] migrate status  exit non-zero if any are pending
//
// The worker command runs the Temporal worker that executes the site
// workflow. It's a separate process with its own small config file (only
// databaseUrl, health, and temporal; see config.Worker), so it never receives
// the issuing CA key, Dex credentials, or serving TLS material. It refuses to
// start until the database has every migration and Temporal answers, and
// stops gracefully on SIGINT or SIGTERM:
//
//	controlplane worker --config /etc/tmprl/worker.yaml
//
// The bootstrap command creates the platform account and puts the connector
// whose users can act as global admin, platform.bootstrap, in Dex. Run it once
// after the first migration (the server refuses to start until it has), and
// again whenever the platform connector's settings change. It reads the
// client secret from $PLATFORM_CLIENT_SECRET:
//
//	controlplane [flags] bootstrap \
//	    --platform-issuer https://idp.example.com \
//	    --platform-client-id tmprl \
//	    --platform-admin-claim groups=platform-admins \
//	    --dex-grpc-addr dex:5557 --dex-issuer https://cp.example.com/auth \
//	    --dex-web-url https://dex.dex.svc:5554/auth \
//	    --dex-ca-file ca.pem --dex-cert-file tls.crt --dex-key-file tls.key
//
// It is idempotent: each run replaces platform.bootstrap with the flags, so
// whatever runs it owns that connector, and changes made through the API are
// discarded. The Helm chart runs it on every install and upgrade, so change
// the connector through the chart's values (controlplane.bootstrap), and
// manage any other platform connector through the API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"github.com/urfave/cli/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	crlog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/app"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/worker"
	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// databaseConnectTimeout bounds connecting to the database for the
	// migrate and bootstrap commands.
	databaseConnectTimeout = 30 * time.Second

	// dexTimeout bounds each of the bootstrap command's two stretches of
	// work in Dex: dialing it, and putting the platform connector while
	// holding the platform account's row lock.
	dexTimeout = 30 * time.Second

	// platformConnectorID is the Dex connector bootstrap owns.
	platformConnectorID = "platform.bootstrap"

	// platformConnectorName is the platform connector's name on Dex's login
	// page.
	platformConnectorName = "Platform"
)

// zapFlagNames are the controller-runtime zap flags the root command accepts.
// zap-devel is the only boolean.
var zapFlagNames = []string{"zap-log-level", "zap-encoder", "zap-stacktrace-level"}

func main() {
	os.Exit(run())
}

// run is main without os.Exit, so deferred cleanup runs on every path. It
// returns the process exit code.
func run() int {
	var log logr.Logger

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := newCommand(&log).Run(ctx, os.Args); err != nil {
		if log.GetSink() == nil {
			// The error came before the logger was built (a bad flag, say).
			fmt.Fprintln(os.Stderr, "error:", err)
		} else {
			log.Error(err, "command failed")
		}
		return 1
	}

	return 0
}

// newCommand builds the controlplane command tree. Its Before hook builds the
// logger from the zap flags and stores it in log, so every subcommand shares
// it, and so run can report errors through it.
func newCommand(log *logr.Logger) *cli.Command {
	databaseURL := &cli.StringFlag{
		Name:    "database-url",
		Sources: cli.EnvVars("DATABASE_URL"),
		Usage: "Postgres connection URL for the migrate commands. Defaults to $DATABASE_URL; prefer the " +
			"environment variable, since flags show up in process listings. The server reads databaseUrl " +
			"from --config instead, falling back to $DATABASE_URL.",
	}

	flags := []cli.Flag{
		databaseURL,
		&cli.BoolFlag{Name: "zap-devel", Usage: "Development mode defaults (zap)."},
	}
	for _, name := range zapFlagNames {
		flags = append(flags, &cli.StringFlag{Name: name, Usage: "Passed through to the controller-runtime zap logger."})
	}

	return &cli.Command{
		Name:    "controlplane",
		Usage:   "Run the tmprl-connector control plane API server.",
		Version: fmt.Sprintf("%s (commit %s, built %s)", build.Version, build.Commit, build.BuildTime),
		Flags:   flags,
		// Return exit errors instead of exiting, so run owns the exit code.
		ExitErrHandler: func(context.Context, *cli.Command, error) {},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			l, err := newLogger(cmd)
			if err != nil {
				return ctx, err
			}
			*log = l

			// The TLS and issuing CA certwatchers log through controller-runtime's
			// global logger. Unset, it drops their output (including failed
			// reloads) and prints a "SetLogger was never called" stack trace
			// after 30s.
			crlog.SetLogger(l)
			return ctx, nil
		},
		Commands: []*cli.Command{
			{
				Name:  "serve",
				Usage: "Run the API server until interrupted.",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name: "config",
						Usage: "YAML file of the server's settings (listeners, TLS, OIDC fetching, denylist, " +
							"issuing CA, ...).",
						Required: true,
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return serve(ctx, cmd.String("config"), *log)
				},
			},
			{
				Name:  "worker",
				Usage: "Run the Temporal worker until interrupted.",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     "config",
						Usage:    "YAML file of the worker's settings (databaseUrl, health, temporal).",
						Required: true,
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return runWorker(ctx, cmd.String("config"), *log)
				},
			},
			{
				Name: "bootstrap",
				Usage: "Create the platform account and put its connector, platform.bootstrap, in Dex. " +
					"Idempotent.",
				Description: "Creates the platform account if needed and creates or replaces the Dex " +
					"connector platform.bootstrap, allowing it on the platform account's Dex client. Users " +
					"must carry at least one admin claim. Each run resets the connector to these flags, " +
					"discarding API changes, so whatever runs it (the Helm chart, on every install and " +
					"upgrade) owns that connector; manage other platform connectors through the API.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "platform-issuer", Usage: "Issuer URL of the platform's upstream OIDC provider.", Required: true},
					&cli.StringFlag{Name: "platform-client-id", Usage: "OAuth client ID Dex signs in with at the upstream.", Required: true},
					&cli.StringFlag{
						Name:    "platform-client-secret",
						Sources: cli.EnvVars("PLATFORM_CLIENT_SECRET"),
						Usage: "OAuth client secret for --platform-client-id. Defaults to $PLATFORM_CLIENT_SECRET; " +
							"prefer the environment variable, since flags show up in process listings.",
					},
					&cli.StringSliceFlag{
						Name:  "platform-admin-claim",
						Usage: "Claim that grants global admin, as name=value. Repeat for more. At least one is required.",
					},
					&cli.StringSliceFlag{
						Name: "platform-scopes",
						Usage: "Scopes Dex requests from the upstream. Keep profile: Dex's OIDC connector " +
							"rejects a sign-in whose upstream token has no name claim, which most " +
							"upstreams only send for it.",
						Value: []string{"openid", "profile", "email", "groups"},
					},
					&cli.BoolFlag{
						Name:  "platform-insecure-enable-groups",
						Usage: "Pass the upstream's groups claim through Dex.",
						Value: true,
					},
					&cli.StringFlag{Name: "dex-grpc-addr", Usage: "host:port of Dex's gRPC API.", Required: true},
					&cli.StringFlag{Name: "dex-issuer", Usage: "Dex's issuer URL.", Required: true},
					&cli.StringFlag{
						Name:     "dex-web-url",
						Usage:    "Dex's in-cluster web endpoint (the server's dex.webUrl). No connector may use its host.",
						Required: true,
					},
					&cli.StringFlag{Name: "dex-ca-file", Usage: "PEM roots that sign Dex's gRPC server certificate.", Required: true},
					&cli.StringFlag{Name: "dex-cert-file", Usage: "PEM client certificate for Dex's gRPC API.", Required: true},
					&cli.StringFlag{Name: "dex-key-file", Usage: "PEM private key for --dex-cert-file.", Required: true},
					&cli.StringSliceFlag{
						Name:  "dex-allowed-private-host",
						Usage: "Issuer host that may resolve to an internal address. Repeat for more.",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					spec, err := bootstrapSpec(cmd)
					if err != nil {
						return err
					}
					return withStore(ctx, cmd, func(ctx context.Context, st *store.Store) error {
						return bootstrap(ctx, st, dexConfig(cmd), spec, dexTimeout)
					})
				},
			},
			{
				Name:  "migrate",
				Usage: "Manage the database schema.",
				Commands: []*cli.Command{
					{
						Name:  "up",
						Usage: "Apply pending migrations.",
						Action: func(ctx context.Context, cmd *cli.Command) error {
							return withStore(ctx, cmd, migrateUp)
						},
					},
					{
						Name:  "status",
						Usage: "Exit non-zero if any migrations are pending.",
						Action: func(ctx context.Context, cmd *cli.Command) error {
							return withStore(ctx, cmd, migrateStatus)
						},
					},
				},
			},
		},
	}
}

// newLogger builds the logger from the zap flags the user set. The flags are
// handed to zap's own flag bindings, so their parsing stays zap's.
func newLogger(cmd *cli.Command) (logr.Logger, error) {
	var opts zap.Options
	fs := flag.NewFlagSet("zap", flag.ContinueOnError)
	opts.BindFlags(fs)

	for _, name := range zapFlagNames {
		if !cmd.IsSet(name) {
			continue
		}
		if err := fs.Set(name, cmd.String(name)); err != nil {
			return logr.Logger{}, fmt.Errorf("invalid --%s: %w", name, err)
		}
	}
	if cmd.IsSet("zap-devel") {
		if err := fs.Set("zap-devel", strconv.FormatBool(cmd.Bool("zap-devel"))); err != nil {
			return logr.Logger{}, fmt.Errorf("invalid --zap-devel: %w", err)
		}
	}

	return zap.New(zap.UseFlagOptions(&opts)), nil
}

// serve runs the API server with the settings in configFile until ctx is
// cancelled.
func serve(ctx context.Context, configFile string, log logr.Logger) error {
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
		return fmt.Errorf("server exited with error: %w", err)
	}

	log.Info("server stopped")
	return nil
}

// runWorker runs the Temporal worker with the settings in configFile until ctx
// is cancelled.
func runWorker(ctx context.Context, configFile string, log logr.Logger) error {
	log.Info("starting worker",
		"version", build.Version,
		"commit", build.Commit,
		"buildTime", build.BuildTime,
	)

	err := app.Run(app.Options{
		Context: ctx,
		Config:  config.WorkerFromFile(configFile),
		Logger:  log,
		Store:   store.Module,
	}, worker.Module)
	if err != nil {
		return fmt.Errorf("worker exited with error: %w", err)
	}

	log.Info("worker stopped")
	return nil
}

// withStore opens the database named by --database-url and calls fn with it.
func withStore(ctx context.Context, cmd *cli.Command, fn func(context.Context, *store.Store) error) error {
	databaseURL := cmd.String("database-url")
	if databaseURL == "" {
		return errors.New("no database configured: set --database-url or $DATABASE_URL")
	}

	connectCtx, cancel := context.WithTimeout(ctx, databaseConnectTimeout)
	st, err := store.Open(connectCtx, databaseURL)
	cancel()
	if err != nil {
		return fmt.Errorf("unable to open database: %w", err)
	}
	defer st.Close()

	return fn(ctx, st)
}

// migrateUp applies pending migrations, printing what it did.
func migrateUp(ctx context.Context, st *store.Store) error {
	applied, err := st.Migrate(ctx)
	if err != nil {
		return fmt.Errorf("migrate failed: %w", err)
	}

	for _, v := range applied {
		fmt.Printf("applied migration %d\n", v)
	}
	if len(applied) == 0 {
		fmt.Println("database schema is up to date")
	}
	return nil
}

// migrateStatus fails if any migration is pending.
func migrateStatus(ctx context.Context, st *store.Store) error {
	if err := st.CheckSchema(ctx); err != nil {
		return fmt.Errorf("migrate failed: %w", err)
	}

	fmt.Println("database schema is up to date")
	return nil
}

// bootstrapSpec builds the platform connector from the bootstrap flags. Every
// admin claim becomes a role claim for identity.RoleAdmin, and the connector
// requires one, so a user without any is rejected.
func bootstrapSpec(cmd *cli.Command) (dex.ConnectorSpec, error) {
	secret := cmd.String("platform-client-secret")
	if secret == "" {
		return dex.ConnectorSpec{}, errors.New(
			"no platform client secret: set --platform-client-secret or $PLATFORM_CLIENT_SECRET")
	}

	values := cmd.StringSlice("platform-admin-claim")
	if len(values) == 0 {
		return dex.ConnectorSpec{}, errors.New("at least one --platform-admin-claim name=value is required")
	}

	claims := make([]identity.RoleClaim, 0, len(values))
	for _, v := range values {
		name, value, ok := strings.Cut(v, "=")
		if !ok || name == "" || value == "" {
			return dex.ConnectorSpec{}, fmt.Errorf("invalid --platform-admin-claim %q: expected name=value", v)
		}
		claims = append(claims, identity.RoleClaim{Name: name, Value: value, Role: identity.RoleAdmin})
	}

	return dex.ConnectorSpec{
		Name: platformConnectorName,
		OIDC: dex.OIDCConnector{
			Issuer:               cmd.String("platform-issuer"),
			ClientID:             cmd.String("platform-client-id"),
			ClientSecret:         secret,
			Scopes:               cmd.StringSlice("platform-scopes"),
			InsecureEnableGroups: cmd.Bool("platform-insecure-enable-groups"),
		},
		RequireRoleClaim: true,
		RoleClaims:       claims,
	}, nil
}

// dexConfig builds the Dex client's config from the bootstrap command's
// --dex-* flags.
func dexConfig(cmd *cli.Command) dex.Config {
	return dex.Config{
		Addr:                cmd.String("dex-grpc-addr"),
		Issuer:              cmd.String("dex-issuer"),
		WebURL:              cmd.String("dex-web-url"),
		CAFile:              cmd.String("dex-ca-file"),
		CertFile:            cmd.String("dex-cert-file"),
		KeyFile:             cmd.String("dex-key-file"),
		AllowedPrivateHosts: cmd.StringSlice("dex-allowed-private-host"),
	}
}

// bootstrap creates the platform account and puts its connector in Dex,
// printing what it did. The connector is written while holding the platform
// account's row lock, like the API's writes to it, so a bootstrap racing an
// admin's change can't lose an update to the client's allowed connectors.
//
// Dialing Dex and the locked write each get timeout. Without it, a Dex that
// accepts connections but never answers would hold the platform account's
// lock for as long as the command runs, and new control plane replicas,
// which lock that row to check the platform is bootstrapped, couldn't
// start.
func bootstrap(ctx context.Context, st *store.Store, cfg dex.Config, spec dex.ConnectorSpec, timeout time.Duration) error {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	dexClient, err := dex.Dial(dialCtx, cfg)
	cancel()
	if err != nil {
		return fmt.Errorf("bootstrap failed: dialing Dex at %s: %w", cfg.Addr, dexTimeoutError(err, timeout))
	}
	defer func() { _ = dexClient.Close() }()

	if err := st.Bootstrap(ctx); err != nil {
		return fmt.Errorf("bootstrap failed: %w", err)
	}

	putCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := st.WithAccount(putCtx, identity.PlatformAccountID, true, func(ctx context.Context) error {
		_, err := dexClient.PutConnector(ctx, platformConnectorID, spec)
		return err
	}); err != nil {
		return fmt.Errorf("bootstrap failed: putting connector %s in Dex at %s: %w",
			platformConnectorID, cfg.Addr, dexTimeoutError(err, timeout))
	}

	fmt.Printf("bootstrapped platform account; connector %s for %s\n", platformConnectorID, spec.OIDC.Issuer)
	return nil
}

// dexTimeoutError says Dex gave no answer within timeout when err is a
// deadline expiring, and returns any other err as is.
func dexTimeoutError(err error, timeout time.Duration) error {
	if errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded {
		return fmt.Errorf("no answer from Dex within %s: %w", timeout, err)
	}

	return err
}
