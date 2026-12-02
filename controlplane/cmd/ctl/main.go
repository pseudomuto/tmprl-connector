// Command ctl is the command line client for the control plane. It logs in
// through the user's browser, keeps the login as a context (like kubectl's)
// in $XDG_CONFIG_HOME/tmprl/ctl.yaml, and calls the control plane's API as the
// user:
//
//	ctl login --account <account-id> [--url https://localhost:18444]
//	ctl contexts
//	ctl use <name>
//	ctl logout [name] [--forget]
//
// Output is a table by default; -o json or -o yaml prints the response.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

func main() {
	os.Exit(run())
}

// run is main without os.Exit, so deferred cleanup runs on every path. It
// returns the process exit code.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal cancels ctx. Restore the default handling then, so a
	// second one kills the process even while it waits on something ctx
	// can't interrupt, such as another process's lock on the config file.
	context.AfterFunc(ctx, stop)

	env := ctl.Env{
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		Interactive: term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())),
		Login:       auth.BrowserLogin{Out: os.Stderr, Open: auth.OpenBrowser},
		ShowAdmin:   ctl.AdminVisible(os.Args[1:], configPath()),
	}

	if err := ctl.NewCommand(env).Run(ctx, os.Args); err != nil {
		fmt.Fprintln(os.Stderr, describe(err))
		return 1
	}

	return 0
}

// configPath returns the contexts file ctl will read unless --config says
// otherwise, for deciding whether to show the admin group: $TMPRL_CTL_CONFIG,
// else the default location. It's empty if that can't be worked out.
func configPath() string {
	if p := os.Getenv("TMPRL_CTL_CONFIG"); p != "" {
		return p
	}

	p, err := config.DefaultPath()
	if err != nil {
		return ""
	}

	return p
}

// describe formats err for the terminal: a login prompt as is, anything else
// through client.Describe (RPC errors with their code and hints).
func describe(err error) string {
	if _, ok := errors.AsType[*auth.LoginRequiredError](err); ok {
		return err.Error()
	}

	return client.Describe(err)
}
