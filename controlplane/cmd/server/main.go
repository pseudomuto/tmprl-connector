// Command controlplane runs the control plane API server: the one users call,
// with OIDC bearer tokens, to manage accounts and issue service accounts'
// first certificates. It never asks for client certificates, so it works
// behind any TLS-terminating proxy.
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
// The bootstrap command creates the platform account and registers the OIDC
// provider whose tokens can act as global admin. Run it once after the first
// migration, and again whenever the platform provider's claims change:
//
//	controlplane [flags] bootstrap \
//	    --platform-issuer https://idp.example.com \
//	    --platform-audience tmprl \
//	    --platform-admin-claim groups=platform-admins
//
// It is idempotent: the same issuer and audience update the existing
// provider's claims. A different issuer or audience adds another platform
// provider rather than replacing the first.
//
// Whatever runs it owns that provider: each run resets its role claims and
// require_role_claim to the flags, discarding changes made through the API.
// The Helm chart runs it on every install and upgrade, so change the
// provider's claims through the chart's values (controlplane.bootstrap), and
// manage any other platform provider through the API.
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
	crlog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/app"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/build"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// databaseConnectTimeout bounds connecting to the database for the migrate
// commands.
const databaseConnectTimeout = 30 * time.Second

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
							"service account CA, ...).",
						Required: true,
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return serve(ctx, cmd.String("config"), *log)
				},
			},
			{
				Name: "bootstrap",
				Usage: "Create the platform account and register its OIDC provider. Idempotent for the same " +
					"issuer and audience; a different pair adds another platform provider.",
				Description: "Creates the platform account if needed and upserts a provider keyed by " +
					"(issuer, audience). Re-running with the same pair updates its admin claims and keeps its ID. " +
					"Running with a different issuer or audience ADDS another platform provider; it does not " +
					"replace the first. Tokens must carry at least one admin claim. Each run resets that provider's " +
					"role claims and require_role_claim to these flags, discarding API changes, so whatever runs " +
					"it (the Helm chart, on every install and upgrade) owns that provider; manage other platform " +
					"providers through the API.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "platform-issuer", Usage: "Issuer URL of the platform OIDC provider.", Required: true},
					&cli.StringFlag{Name: "platform-audience", Usage: "Audience its tokens must carry.", Required: true},
					&cli.StringSliceFlag{
						Name:  "platform-admin-claim",
						Usage: "Claim that grants global admin, as name=value. Repeat for more. At least one is required.",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					spec, err := bootstrapSpec(cmd)
					if err != nil {
						return err
					}
					return withStore(ctx, cmd, func(ctx context.Context, st *store.Store) error {
						return bootstrap(ctx, st, spec)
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

// bootstrapSpec builds the platform provider from the bootstrap flags. Every
// admin claim becomes a role claim for identity.RoleAdmin, and the provider
// requires one, so a token without any is rejected.
func bootstrapSpec(cmd *cli.Command) (store.IdentityProviderSpec, error) {
	values := cmd.StringSlice("platform-admin-claim")
	if len(values) == 0 {
		return store.IdentityProviderSpec{}, errors.New("at least one --platform-admin-claim name=value is required")
	}

	claims := make([]identity.RoleClaim, 0, len(values))
	for _, v := range values {
		name, value, ok := strings.Cut(v, "=")
		if !ok || name == "" || value == "" {
			return store.IdentityProviderSpec{}, fmt.Errorf(
				"invalid --platform-admin-claim %q: expected name=value", v)
		}
		claims = append(claims, identity.RoleClaim{Name: name, Value: value, Role: identity.RoleAdmin})
	}

	return store.IdentityProviderSpec{
		Issuer:           cmd.String("platform-issuer"),
		Audience:         cmd.String("platform-audience"),
		RequireRoleClaim: true,
		RoleClaims:       claims,
	}, nil
}

// bootstrap creates the platform account and upserts its provider, printing
// what it did.
func bootstrap(ctx context.Context, st *store.Store, spec store.IdentityProviderSpec) error {
	p, err := st.Bootstrap(ctx, spec)
	if err != nil {
		return fmt.Errorf("bootstrap failed: %w", err)
	}

	fmt.Printf("bootstrapped platform account; provider %d for %s\n", p.ID, spec.Issuer)
	return nil
}
