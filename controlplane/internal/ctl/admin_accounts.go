package ctl

import (
	"context"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"
	"google.golang.org/protobuf/proto"

	accountsv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
)

// adminAccountsCommand is the admin accounts group.
func (e Env) adminAccountsCommand() *cli.Command {
	return &cli.Command{
		Name:  "accounts",
		Usage: "Manage accounts.",
		Commands: []*cli.Command{
			{
				Name:  "create",
				Usage: "Create an account.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "The account's display name.", Required: true},
				},
				Action: e.createAccount,
			},
			{
				Name:      "get",
				Usage:     "Show an account.",
				ArgsUsage: "<id>",
				Action:    e.getAccount,
			},
			{
				Name:  "list",
				Usage: "List accounts.",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "include-deleted", Usage: "Include deleted accounts."},
				},
				Action: e.listAccounts,
			},
			{
				Name:      "update",
				Usage:     "Rename an account.",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "The account's new display name.", Required: true},
				},
				Action: e.updateAccount,
			},
			{
				Name:      "delete",
				Usage:     "Delete an account.",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "Delete without asking."},
				},
				Action: e.deleteAccount,
			},
			{
				Name:      "undelete",
				Usage:     "Restore a deleted account.",
				ArgsUsage: "<id>",
				Action:    e.undeleteAccount,
			},
		},
	}
}

func (e Env) createAccount(ctx context.Context, cmd *cli.Command) error {
	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	name := cmd.String("name")
	resp, err := accountsv1.NewAccountsServiceClient(conn).
		Create(ctx, accountsv1.CreateRequest_builder{Name: &name}.Build())
	if err != nil {
		return fmt.Errorf("creating account %q: %w", name, err)
	}

	return e.printAccounts(cmd, resp, resp.GetAccount())
}

func (e Env) getAccount(ctx context.Context, cmd *cli.Command) error {
	id, err := accountArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := accountsv1.NewAccountsServiceClient(conn).Get(ctx, accountsv1.GetRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("getting account %q: %w", id, err)
	}

	return e.printAccounts(cmd, resp, resp.GetAccount())
}

// listAccounts follows next_page_token until the server has no more pages, so
// the output is one table, or one document, of every account.
func (e Env) listAccounts(ctx context.Context, cmd *cli.Command) error {
	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	var (
		accounts []*accountsv1.Account
		token    string
		svc      = accountsv1.NewAccountsServiceClient(conn)
	)
	for {
		resp, err := svc.List(ctx, accountsv1.ListRequest_builder{
			IncludeDeleted: new(cmd.Bool("include-deleted")),
			PageToken:      &token,
		}.Build())
		if err != nil {
			return fmt.Errorf("listing accounts: %w", err)
		}

		accounts = append(accounts, resp.GetAccounts()...)

		next := resp.GetNextPageToken()
		if next == "" {
			break
		}
		if next == token {
			return fmt.Errorf("listing accounts: the server returned the same page token %q twice", next)
		}
		token = next
	}

	all := accountsv1.ListResponse_builder{Accounts: accounts}.Build()
	return e.printAccounts(cmd, all, accounts...)
}

func (e Env) updateAccount(ctx context.Context, cmd *cli.Command) error {
	id, err := accountArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := accountsv1.NewAccountsServiceClient(conn).
		Update(ctx, accountsv1.UpdateRequest_builder{Id: &id, Name: new(cmd.String("name"))}.Build())
	if err != nil {
		return fmt.Errorf("updating account %q: %w", id, err)
	}

	return e.printAccounts(cmd, resp, resp.GetAccount())
}

func (e Env) deleteAccount(ctx context.Context, cmd *cli.Command) error {
	id, err := accountArg(cmd)
	if err != nil {
		return err
	}

	if ok, err := e.confirmDelete(cmd, "account", id); err != nil || !ok {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := accountsv1.NewAccountsServiceClient(conn).
		Delete(ctx, accountsv1.DeleteRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("deleting account %q: %w", id, err)
	}

	return e.printAccounts(cmd, resp, resp.GetAccount())
}

func (e Env) undeleteAccount(ctx context.Context, cmd *cli.Command) error {
	id, err := accountArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := accountsv1.NewAccountsServiceClient(conn).
		Undelete(ctx, accountsv1.UndeleteRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("undeleting account %q: %w", id, err)
	}

	return e.printAccounts(cmd, resp, resp.GetAccount())
}

// printAccounts prints resp as the -o format asks, or as a table of accounts.
func (e Env) printAccounts(cmd *cli.Command, resp proto.Message, accounts ...*accountsv1.Account) error {
	return printResult(e.Stdout, cmd.String("output"), resp, accountTable(accounts))
}

// accountArg returns the account ID argument, which must be the only one.
func accountArg(cmd *cli.Command) (string, error) {
	if cmd.NArg() != 1 {
		return "", fmt.Errorf(
			"expected exactly one account ID, got %d: use %s %s", cmd.NArg(), cmd.FullName(), cmd.ArgsUsage)
	}

	return cmd.Args().First(), nil
}

func accountTable(accounts []*accountsv1.Account) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		_, _ = fmt.Fprintln(tw, "ID\tNAME\tCREATED\tDELETED")
		for _, a := range accounts {
			var created, deleted string
			if a.HasCreatedAt() {
				created = a.GetCreatedAt().AsTime().UTC().Format(time.RFC3339)
			}
			if a.HasDeletedAt() {
				deleted = a.GetDeletedAt().AsTime().UTC().Format(time.RFC3339)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.GetId(), a.GetName(), created, deleted)
		}
	}
}
