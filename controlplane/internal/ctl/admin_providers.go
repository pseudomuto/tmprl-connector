package ctl

import (
	"context"
	"errors"
	"fmt"

	"github.com/urfave/cli/v3"

	identityadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// adminProvidersCommand is the admin providers group, for any account's
// identity providers. It works like providers, plus a required --account.
func (e Env) adminProvidersCommand() *cli.Command {
	account := func(flags ...cli.Flag) []cli.Flag {
		return append([]cli.Flag{
			&cli.StringFlag{Name: "account", Usage: "The ID of the account whose providers to manage."},
		}, flags...)
	}

	return &cli.Command{
		Name:  "providers",
		Usage: "Manage any account's identity providers.",
		Commands: []*cli.Command{
			{
				Name:   "create",
				Usage:  "Create an identity provider in an account from a spec file.",
				Flags:  account(providerSpecFlags()...),
				Action: e.adminCreateProvider,
			},
			{
				Name:      "get",
				Usage:     "Show an account's identity provider.",
				ArgsUsage: "<id>",
				Flags:     account(),
				Action:    e.adminGetProvider,
			},
			{
				Name:   "list",
				Usage:  "List an account's identity providers.",
				Flags:  account(),
				Action: e.adminListProviders,
			},
			{
				Name:      "update",
				Usage:     "Replace an account's identity provider's spec. Without a secret, the current one is kept.",
				ArgsUsage: "<id>",
				Flags:     account(providerSpecFlags()...),
				Action:    e.adminUpdateProvider,
			},
			{
				Name:      "delete",
				Usage:     "Delete an account's identity provider.",
				ArgsUsage: "<id>",
				Flags:     account(deleteFlags()...),
				Action:    e.adminDeleteProvider,
			},
		},
	}
}

func (e Env) adminCreateProvider(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	spec, err := e.readSpec(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityadminv1.NewIdentityAdminServiceClient(conn).
		CreateProvider(ctx, identityadminv1.CreateProviderRequest_builder{AccountId: &account, Spec: spec}.Build())
	if err != nil {
		return fmt.Errorf("creating provider in account %q: %w", account, err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

func (e Env) adminGetProvider(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	id, err := providerArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityadminv1.NewIdentityAdminServiceClient(conn).
		GetProvider(ctx, identityadminv1.GetProviderRequest_builder{AccountId: &account, Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("getting provider %q in account %q: %w", id, account, err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

func (e Env) adminListProviders(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityadminv1.NewIdentityAdminServiceClient(conn).
		ListProviders(ctx, identityadminv1.ListProvidersRequest_builder{AccountId: &account}.Build())
	if err != nil {
		return fmt.Errorf("listing providers in account %q: %w", account, err)
	}

	return e.printProviders(cmd, resp, resp.GetProviders()...)
}

func (e Env) adminUpdateProvider(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	id, err := providerArg(cmd)
	if err != nil {
		return err
	}

	spec, err := e.readSpec(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityadminv1.NewIdentityAdminServiceClient(conn).
		UpdateProvider(ctx, identityadminv1.UpdateProviderRequest_builder{AccountId: &account, Id: &id, Spec: spec}.Build())
	if err != nil {
		return fmt.Errorf("updating provider %q in account %q: %w", id, account, err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

func (e Env) adminDeleteProvider(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	id, err := providerArg(cmd)
	if err != nil {
		return err
	}

	if ok, err := e.confirmDelete(cmd, "provider", id); err != nil || !ok {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityadminv1.NewIdentityAdminServiceClient(conn).
		DeleteProvider(ctx, identityadminv1.DeleteProviderRequest_builder{AccountId: &account, Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("deleting provider %q in account %q: %w", id, account, err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

// accountFlag returns --account, which must be set and a valid account ID,
// so a typo fails before ctl dials the control plane.
func accountFlag(cmd *cli.Command) (string, error) {
	account := cmd.String("account")
	if account == "" {
		return "", errors.New("--account is required: pass the ID of the account to manage")
	}

	if err := identity.ValidateAccountID(account); err != nil {
		return "", fmt.Errorf("invalid --account: %w", err)
	}

	return account, nil
}
