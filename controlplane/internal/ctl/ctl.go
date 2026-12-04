package ctl

import (
	"context"
	"fmt"
	"io"

	"github.com/urfave/cli/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
	"github.com/pseudomuto/tmprl-connector/internal/build"
)

const (
	// formatTable, formatJSON, and formatYAML are the -o values.
	formatTable = "table"
	formatJSON  = "json"
	formatYAML  = "yaml"
)

// Env is what ctl runs against, so tests can stand in for the process.
type Env struct {
	// Stdin, Stdout, and Stderr are the command's standard streams.
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// ConfigPath is the default of --config. Empty means
	// config.DefaultPath().
	ConfigPath string
	// Interactive says a user is at a terminal, so an expired login may
	// prompt for a new one instead of failing.
	Interactive bool
	// Login logs in with the user's browser, for login and for expired
	// sessions.
	Login auth.Loginer
	// ShowAdmin lists the admin group in help. It's only a courtesy for
	// global admins (see AdminVisible): the group works either way, and the
	// control plane decides who may use it.
	ShowAdmin bool
}

// NewCommand builds the ctl command tree.
func NewCommand(env Env) *cli.Command {
	return &cli.Command{
		Name:      "ctl",
		Usage:     "Manage your account on a tmprl-connector control plane.",
		Version:   fmt.Sprintf("%s (commit %s, built %s)", build.Version, build.Commit, build.BuildTime),
		Reader:    env.Stdin,
		Writer:    env.Stdout,
		ErrWriter: env.Stderr,
		// Return errors instead of exiting, so main owns the exit code and
		// how errors are printed.
		ExitErrHandler: func(context.Context, *cli.Command, error) {},
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "config",
				Value:   env.ConfigPath,
				Sources: cli.EnvVars("TMPRL_CTL_CONFIG"),
				Usage: "File holding your login contexts. Defaults to $XDG_CONFIG_HOME/tmprl/ctl.yaml, " +
					"else ~/.config/tmprl/ctl.yaml.",
			},
			&cli.StringFlag{
				Name:  "context",
				Usage: "Context to use instead of the current one.",
			},
			&cli.StringFlag{
				Name:    "output",
				Aliases: []string{"o"},
				Value:   formatTable,
				Usage:   "Output format: table, json, or yaml.",
			},
		},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			switch f := cmd.String("output"); f {
			case formatTable, formatJSON, formatYAML:
				return ctx, nil
			default:
				return ctx, fmt.Errorf("unknown output format %q: use table, json, or yaml", f)
			}
		},
		Commands: []*cli.Command{
			env.loginCommand(),
			env.logoutCommand(),
			env.useCommand(),
			env.contextsCommand(),
			env.sitesCommand(),
			env.tasksCommand(),
			env.providersCommand(),
			env.whoamiCommand(),
			env.adminCommand(),
		},
	}
}

// conn dials the control plane of the context named by --context, or the
// current one. The returned context is a copy, so commands can read it
// without holding the config file. The connection's credentials come from a
// session, which refreshes the token or logs in again when it needs to.
func (e Env) conn(_ context.Context, cmd *cli.Command) (*grpc.ClientConn, *config.Context, error) {
	path, err := e.configPath(cmd)
	if err != nil {
		return nil, nil, err
	}

	c, err := e.resolve(path, cmd)
	if err != nil {
		return nil, nil, err
	}

	session := &auth.Session{
		ConfigPath:  path,
		Context:     c.Name,
		Login:       e.Login,
		Interactive: e.Interactive,
	}

	conn, err := client.Dial(c.GRPCAddress, c.CAFile, session.Credentials(),
		grpc.WithChainUnaryInterceptor(credentialsErrors(session)))
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to the control plane for context %q: %w", c.Name, err)
	}

	return conn, c, nil
}

// credentialsErrors returns an interceptor that, when an RPC fails
// UNAUTHENTICATED because the session's credentials failed (an expired
// login with nobody to log in again, an unreadable config file), returns
// that error instead of gRPC's status, which doesn't wrap its cause. So
// commands return plain RPC errors and main prints the real reason.
func credentialsErrors(session *auth.Session) grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context, method string, req, reply any,
		cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		err := invoker(ctx, method, req, reply, cc, opts...)
		if status.Code(err) == codes.Unauthenticated {
			if credsErr := session.CredentialsErr(); credsErr != nil {
				return credsErr
			}
		}

		return err
	}
}

// configPath returns the contexts file: --config (or $TMPRL_CTL_CONFIG), else
// the default location.
func (e Env) configPath(cmd *cli.Command) (string, error) {
	if p := cmd.String("config"); p != "" {
		return p, nil
	}

	return config.DefaultPath()
}

// resolve loads the contexts file and returns a copy of the context named by
// --context, or else the current one.
func (e Env) resolve(path string, cmd *cli.Command) (*config.Context, error) {
	f, err := config.Load(path)
	if err != nil {
		return nil, err
	}

	var c *config.Context
	if name := cmd.String("context"); name != "" {
		c, err = f.Get(name)
	} else {
		c, err = f.Current()
	}
	if err != nil {
		return nil, err
	}

	cp := *c
	return &cp, nil
}
