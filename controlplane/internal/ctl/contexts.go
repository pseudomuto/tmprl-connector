package ctl

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func (e Env) loginCommand() *cli.Command {
	return &cli.Command{
		Name:  "login",
		Usage: "Log in to an account in your browser and save it as a context.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "account", Usage: "ID of the account to log in to.", Required: true},
			&cli.StringFlag{Name: "url", Value: auth.DefaultURL, Usage: "URL of the control plane's auth endpoint."},
			&cli.StringFlag{Name: "name", Usage: "Name for the context. Defaults to the account ID."},
			&cli.StringFlag{Name: "ca-file", Usage: "PEM file of extra root certificates to trust."},
		},
		Action: e.login,
	}
}

func (e Env) logoutCommand() *cli.Command {
	return &cli.Command{
		Name:      "logout",
		Usage:     "Clear a context's tokens (the current context by default).",
		ArgsUsage: "[name]",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "forget", Usage: "Remove the context instead of only clearing its tokens."},
		},
		Action: e.logout,
	}
}

func (e Env) useCommand() *cli.Command {
	return &cli.Command{
		Name:      "use",
		Usage:     "Make a context the current one.",
		ArgsUsage: "<name>",
		Action:    e.use,
	}
}

func (e Env) contextsCommand() *cli.Command {
	return &cli.Command{
		Name:   "contexts",
		Usage:  "List your contexts.",
		Action: e.contexts,
	}
}

func (e Env) login(ctx context.Context, cmd *cli.Command) error {
	if e.Login == nil {
		return errors.New("no way to log in: this build has no login method")
	}

	account := cmd.String("account")
	if err := identity.ValidateAccountID(account); err != nil {
		return fmt.Errorf("invalid --account: %w", err)
	}

	name := cmd.String("name")
	if name == "" {
		name = account
	}

	path, err := e.configPath(cmd)
	if err != nil {
		return err
	}

	// Load the config now, so a corrupt or over-permissive file fails before
	// the user spends minutes signing in rather than after.
	if _, err := config.Load(path); err != nil {
		return err
	}

	caFile := cmd.String("ca-file")
	if caFile != "" {
		if caFile, err = filepath.Abs(caFile); err != nil {
			return fmt.Errorf("resolving --ca-file: %w", err)
		}
	}

	httpClient, err := auth.HTTPClient(caFile)
	if err != nil {
		return err
	}

	url := cmd.String("url")
	disco, err := auth.Discover(ctx, httpClient, url)
	if err != nil {
		return fmt.Errorf("discovering the control plane at %s: %w", url, err)
	}

	token, err := e.Login.Login(ctx, auth.LoginParams{
		Issuer:     disco.Issuer,
		Account:    account,
		HTTPClient: httpClient,
	})
	if err != nil {
		return fmt.Errorf("logging in to account %s: %w", account, err)
	}

	err = config.Update(path, func(f *config.File) error {
		f.Put(config.Context{
			Name:        name,
			URL:         url,
			Account:     account,
			GRPCAddress: disco.GRPCAddress,
			Issuer:      disco.Issuer,
			CAFile:      caFile,
			Token:       token,
		})
		f.CurrentContext = name
		return nil
	})
	if err != nil {
		return fmt.Errorf("saving context %q: %w", name, err)
	}

	_, err = fmt.Fprintf(e.Stdout, "Logged in to %s as context %q.\n", account, name)
	return err
}

func (e Env) logout(_ context.Context, cmd *cli.Command) error {
	path, err := e.configPath(cmd)
	if err != nil {
		return err
	}

	var name string
	forget := cmd.Bool("forget")
	err = config.Update(path, func(f *config.File) error {
		name = cmd.Args().First()
		if name == "" {
			c, err := f.Current()
			if err != nil {
				return err
			}
			name = c.Name
		}

		if forget {
			return f.Remove(name)
		}

		c, err := f.Get(name)
		if err != nil {
			return err
		}
		c.Token = config.Token{}
		return nil
	})
	if err != nil {
		return fmt.Errorf("logging out: %w", err)
	}

	if forget {
		_, err = fmt.Fprintf(e.Stdout, "Removed context %q.\n", name)
	} else {
		_, err = fmt.Fprintf(e.Stdout, "Logged out of context %q.\n", name)
	}
	return err
}

func (e Env) use(_ context.Context, cmd *cli.Command) error {
	name := cmd.Args().First()
	if name == "" || cmd.Args().Len() > 1 {
		return errors.New("usage: ctl use <name>")
	}

	path, err := e.configPath(cmd)
	if err != nil {
		return err
	}

	err = config.Update(path, func(f *config.File) error {
		if _, err := f.Get(name); err != nil {
			return fmt.Errorf("%w; %s", err, knownContexts(f))
		}

		f.CurrentContext = name
		return nil
	})
	if err != nil {
		return fmt.Errorf("switching context: %w", err)
	}

	_, err = fmt.Fprintf(e.Stdout, "Switched to context %q.\n", name)
	return err
}

// contexts lists the contexts as a table. There's no json or yaml form: a
// context holds tokens, and a structured dump invites piping them around.
func (e Env) contexts(_ context.Context, cmd *cli.Command) error {
	if cmd.String("output") != formatTable {
		return errors.New("contexts only supports table output")
	}

	path, err := e.configPath(cmd)
	if err != nil {
		return err
	}

	f, err := config.Load(path)
	if err != nil {
		return err
	}

	tw := newTable(e.Stdout)
	_, _ = fmt.Fprintln(tw, "CURRENT\tNAME\tACCOUNT\tURL\tSTATUS")
	for _, c := range f.Contexts {
		current := ""
		if c.Name == f.CurrentContext {
			current = "*"
		}

		status := "expired"
		switch {
		case c.Token.IDToken == "":
			status = "logged out"
		case c.Token.Expiry.After(time.Now()):
			status = "valid"
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", current, c.Name, c.Account, c.URL, status)
	}

	return flush(tw)
}

// knownContexts says which contexts f has, for errors about an unknown one.
func knownContexts(f *config.File) string {
	if len(f.Contexts) == 0 {
		return "there are none; run: ctl login --account <account-id>"
	}

	names := make([]string, len(f.Contexts))
	for i, c := range f.Contexts {
		names[i] = c.Name
	}
	return "known contexts: " + strings.Join(names, ", ")
}
