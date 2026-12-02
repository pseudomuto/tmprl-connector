package ctl

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"sigs.k8s.io/yaml"

	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
)

// providersCommand is the providers group, for the account's identity
// providers.
func (e Env) providersCommand() *cli.Command {
	specFlags := providerSpecFlags()

	return &cli.Command{
		Name:  "providers",
		Usage: "Manage your account's identity providers.",
		Commands: []*cli.Command{
			{
				Name:   "create",
				Usage:  "Create an identity provider from a spec file.",
				Flags:  specFlags,
				Action: e.createProvider,
			},
			{
				Name:      "get",
				Usage:     "Show an identity provider.",
				ArgsUsage: "<id>",
				Action:    e.getProvider,
			},
			{
				Name:   "list",
				Usage:  "List your account's identity providers.",
				Action: e.listProviders,
			},
			{
				Name:      "update",
				Usage:     "Replace an identity provider's spec. Without a secret, the current one is kept.",
				ArgsUsage: "<id>",
				Flags:     specFlags,
				Action:    e.updateProvider,
			},
			{
				Name:      "delete",
				Usage:     "Delete an identity provider.",
				ArgsUsage: "<id>",
				Flags:     deleteFlags(),
				Action:    e.deleteProvider,
			},
		},
	}
}

func (e Env) createProvider(ctx context.Context, cmd *cli.Command) error {
	spec, err := e.readSpec(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityv1.NewIdentityServiceClient(conn).
		CreateProvider(ctx, identityv1.CreateProviderRequest_builder{Spec: spec}.Build())
	if err != nil {
		return fmt.Errorf("creating provider: %w", err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

func (e Env) getProvider(ctx context.Context, cmd *cli.Command) error {
	id, err := providerArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityv1.NewIdentityServiceClient(conn).
		GetProvider(ctx, identityv1.GetProviderRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("getting provider %q: %w", id, err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

func (e Env) listProviders(ctx context.Context, cmd *cli.Command) error {
	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := identityv1.NewIdentityServiceClient(conn).
		ListProviders(ctx, identityv1.ListProvidersRequest_builder{}.Build())
	if err != nil {
		return fmt.Errorf("listing providers: %w", err)
	}

	return e.printProviders(cmd, resp, resp.GetProviders()...)
}

func (e Env) updateProvider(ctx context.Context, cmd *cli.Command) error {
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

	resp, err := identityv1.NewIdentityServiceClient(conn).
		UpdateProvider(ctx, identityv1.UpdateProviderRequest_builder{Id: &id, Spec: spec}.Build())
	if err != nil {
		return fmt.Errorf("updating provider %q: %w", id, err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

func (e Env) deleteProvider(ctx context.Context, cmd *cli.Command) error {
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

	resp, err := identityv1.NewIdentityServiceClient(conn).
		DeleteProvider(ctx, identityv1.DeleteProviderRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("deleting provider %q: %w", id, err)
	}

	return e.printProviders(cmd, resp, resp.GetProvider())
}

// providerSpecFlags are the flags of the commands that take a provider spec.
func providerSpecFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:     "file",
			Aliases:  []string{"f"},
			Usage:    "YAML file holding the provider spec (without clientSecret).",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "client-secret-file",
			Usage: "File holding the OIDC client secret, or - to read it from standard input.",
		},
	}
}

// deleteFlags are the flags of the delete commands.
func deleteFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "Delete without asking."},
	}
}

// readSpec loads the spec from --file and, when --client-secret-file is set,
// adds the secret it holds. The secret never comes from the spec file, so it
// stays out of anything checked in or shared.
func (e Env) readSpec(cmd *cli.Command) (*identityv1.ProviderSpec, error) {
	path := cmd.String("file")

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the provider spec: %w", err)
	}

	jsonData, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s as YAML: %w", path, err)
	}

	spec := &identityv1.ProviderSpec{}
	if err := (protojson.UnmarshalOptions{}).Unmarshal(jsonData, spec); err != nil {
		return nil, fmt.Errorf("parsing the provider spec in %s: %w", path, err)
	}

	if spec.GetOidc().GetClientSecret() != "" {
		return nil, fmt.Errorf("clientSecret can't be in %s; pass --client-secret-file", path)
	}

	if secretPath := cmd.String("client-secret-file"); secretPath != "" {
		secret, err := e.readSecret(secretPath)
		if err != nil {
			return nil, err
		}

		if !spec.HasOidc() {
			return nil, fmt.Errorf("--client-secret-file needs an oidc section in %s", path)
		}
		spec.GetOidc().SetClientSecret(secret)
	}

	return spec, nil
}

// readSecret returns the contents of the file at path, or of standard input
// for "-", without one trailing newline. Errors never include the contents.
func (e Env) readSecret(path string) (string, error) {
	var (
		data []byte
		err  error
	)
	if path == "-" {
		data, err = io.ReadAll(e.Stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return "", fmt.Errorf("reading the client secret from %s: %w", path, err)
	}

	secret := string(data)
	if rest, ok := strings.CutSuffix(secret, "\r\n"); ok {
		secret = rest
	} else {
		secret = strings.TrimSuffix(secret, "\n")
	}

	if secret == "" {
		source := "client secret file " + path
		if path == "-" {
			source = "client secret from stdin"
		}

		// An empty secret would read as "keep the current one" on update.
		return "", fmt.Errorf("%s is empty: pass the new secret, or leave out --client-secret-file", source)
	}

	return secret, nil
}

// printProviders prints resp as the -o format asks, or as a table of
// providers.
func (e Env) printProviders(cmd *cli.Command, resp proto.Message, providers ...*identityv1.Provider) error {
	return printResult(e.Stdout, cmd.String("output"), resp, providerTable(providers))
}

// providerArg returns the provider ID argument, which must be the only one.
func providerArg(cmd *cli.Command) (string, error) {
	if cmd.NArg() != 1 {
		return "", fmt.Errorf(
			"expected exactly one provider ID, got %d: use %s %s", cmd.NArg(), cmd.FullName(), cmd.ArgsUsage)
	}

	return cmd.Args().First(), nil
}

func providerTable(providers []*identityv1.Provider) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		_, _ = fmt.Fprintln(tw, "ID\tNAME\tISSUER\tROLE CLAIMS")
		for _, p := range providers {
			spec := p.GetSpec()
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
				p.GetId(), spec.GetName(), spec.GetOidc().GetIssuer(), roleClaims(spec.GetRoleClaims()))
		}
	}
}

// roleClaims renders claims as "name=value:role", for example
// "groups=admins:admin".
func roleClaims(claims []*identityv1.RoleClaim) string {
	parts := make([]string, 0, len(claims))
	for _, c := range claims {
		role := strings.ToLower(strings.TrimPrefix(c.GetRole().String(), "ROLE_"))
		parts = append(parts, fmt.Sprintf("%s=%s:%s", c.GetName(), c.GetValue(), role))
	}

	return strings.Join(parts, ", ")
}
