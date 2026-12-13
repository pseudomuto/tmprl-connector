package ctl

import (
	"context"
	"strings"

	"github.com/urfave/cli/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

// adminHint is what Describe shows under a PermissionDenied from an admin
// command.
const adminHint = "this needs a global admin; check `ctl whoami`"

// AdminVisible reports whether ctl should list the admin group in its help:
// whether the context a command line selects was logged in as a global admin.
// args are the command line's arguments (without the program name). The
// context is the one --context names, else the config file's current one,
// and the file is --config, else configPath.
//
// Hiding admin is only a courtesy. The control plane decides who may use the
// commands, so every failure here (an unreadable, over-permissive, or
// corrupt file, an unknown context, no path at all) answers false instead of
// returning an error, and never keeps ctl --help from printing.
func AdminVisible(args []string, configPath string) bool {
	if p, ok := flagValue(args, "config"); ok {
		configPath = p
	}
	if configPath == "" {
		return false
	}

	f, err := config.Load(configPath)
	if err != nil {
		return false
	}

	var c *config.Context
	if name, ok := flagValue(args, "context"); ok {
		c, err = f.Get(name)
	} else {
		c, err = f.Current()
	}
	if err != nil {
		return false
	}

	return c.HasRole(roleGlobalAdmin)
}

// adminCommand is the admin group, for global admins. Task-specific groups
// (such as accounts) join it by being added to adminSubcommands. It's hidden
// unless env.ShowAdmin, which only affects help.
func (e Env) adminCommand() *cli.Command {
	return &cli.Command{
		Name:     "admin",
		Usage:    "Manage the control plane itself (global admins only).",
		Hidden:   !e.ShowAdmin,
		Commands: e.adminSubcommands(),
	}
}

// adminSubcommands lists the groups under admin. Every command in them gets
// adminHint on its PermissionDenied errors.
func (e Env) adminSubcommands() []*cli.Command {
	cmds := []*cli.Command{
		e.adminAccountsCommand(),
		e.adminProvidersCommand(),
		e.adminSitesCommand(),
		e.adminTasksCommand(),
	}

	for _, c := range cmds {
		hintAdmin(c)
	}
	return cmds
}

// hintAdmin wraps the actions of c and its subcommands so a PermissionDenied
// says a global admin is needed (the default hint, for account admins, would
// mislead here).
func hintAdmin(c *cli.Command) {
	if action := c.Action; action != nil {
		c.Action = func(ctx context.Context, cmd *cli.Command) error {
			err := action(ctx, cmd)
			if status.Code(err) == codes.PermissionDenied {
				err = client.WithHint(err, adminHint)
			}
			return err
		}
	}

	for _, sub := range c.Commands {
		hintAdmin(sub)
	}
}

// flagValue returns the value of the last --name flag in args, in either the
// "--name value" or "--name=value" form, and whether there was one. It stops
// at "--", after which nothing is a flag.
func flagValue(args []string, name string) (string, bool) {
	var (
		value string
		found bool
	)

	long := "--" + name
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return value, found
		case a == long:
			if i+1 < len(args) {
				value, found = args[i+1], true
				i++
			}
		case strings.HasPrefix(a, long+"="):
			value, found = strings.TrimPrefix(a, long+"="), true
		}
	}

	return value, found
}
