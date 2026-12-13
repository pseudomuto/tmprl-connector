package ctl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"
	"google.golang.org/protobuf/proto"

	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
)

// sitesCommand is the sites group. A command defined in another file (such
// as issue-certificate) joins it by being added to sitesSubcommands.
func (e Env) sitesCommand() *cli.Command {
	return &cli.Command{
		Name:     "sites",
		Usage:    "Manage your account's sites.",
		Commands: e.sitesSubcommands(),
	}
}

// sitesSubcommands lists the commands under sites.
func (e Env) sitesSubcommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:      "create",
			Usage:     "Create a site.",
			ArgsUsage: "<id>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "description", Usage: "What the site is for."},
			},
			Action: e.createSite,
		},
		{
			Name:      "get",
			Usage:     "Show a site.",
			ArgsUsage: "<id>",
			Action:    e.getSite,
		},
		{
			Name:   "list",
			Usage:  "List your account's sites.",
			Action: e.listSites,
		},
		{
			Name:      "health",
			Usage:     "Show a site's health.",
			ArgsUsage: "<id>",
			Action:    e.siteHealth,
		},
		{
			Name:      "events",
			Usage:     "List the changes to a site's health, newest first.",
			ArgsUsage: "<id>",
			Action:    e.siteHealthEvents,
		},
		{
			Name:      "update",
			Usage:     "Change a site's description.",
			ArgsUsage: "<id>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "description", Usage: "What the site is for.", Required: true},
			},
			Action: e.updateSite,
		},
		{
			Name:      "delete",
			Usage:     "Delete a site.",
			ArgsUsage: "<id>",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "Delete without asking."},
			},
			Action: e.deleteSite,
		},
		e.issueCertificateCommand(),
	}
}

func (e Env) createSite(ctx context.Context, cmd *cli.Command) error {
	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := sitesv1.NewSitesServiceClient(conn).CreateSite(ctx, sitesv1.CreateSiteRequest_builder{
		Id:          &id,
		Description: new(cmd.String("description")),
	}.Build())
	if err != nil {
		return fmt.Errorf("creating site %q: %w", id, err)
	}

	return e.printSites(cmd, resp, resp.GetSite())
}

func (e Env) getSite(ctx context.Context, cmd *cli.Command) error {
	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := sitesv1.NewSitesServiceClient(conn).GetSite(ctx, sitesv1.GetSiteRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("getting site %q: %w", id, err)
	}

	return e.printSites(cmd, resp, resp.GetSite())
}

func (e Env) listSites(ctx context.Context, cmd *cli.Command) error {
	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := sitesv1.NewSitesServiceClient(conn).ListSites(ctx, sitesv1.ListSitesRequest_builder{}.Build())
	if err != nil {
		return fmt.Errorf("listing sites: %w", err)
	}

	return e.printSites(cmd, resp, resp.GetSites()...)
}

func (e Env) updateSite(ctx context.Context, cmd *cli.Command) error {
	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := sitesv1.NewSitesServiceClient(conn).UpdateSite(ctx, sitesv1.UpdateSiteRequest_builder{
		Id:          &id,
		Description: new(cmd.String("description")),
	}.Build())
	if err != nil {
		return fmt.Errorf("updating site %q: %w", id, err)
	}

	return e.printSites(cmd, resp, resp.GetSite())
}

func (e Env) deleteSite(ctx context.Context, cmd *cli.Command) error {
	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	if ok, err := e.confirmDelete(cmd, "site", id); err != nil || !ok {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := sitesv1.NewSitesServiceClient(conn).DeleteSite(ctx, sitesv1.DeleteSiteRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("deleting site %q: %w", id, err)
	}

	return e.printSites(cmd, resp, resp.GetSite())
}

func (e Env) siteHealth(ctx context.Context, cmd *cli.Command) error {
	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := sitesv1.NewSitesServiceClient(conn).GetSite(ctx, sitesv1.GetSiteRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("getting site %q: %w", id, err)
	}

	return printResult(e.Stdout, cmd.String("output"), resp, healthTable(resp.GetSite()))
}

// siteHealthEvents follows next_page_token until the server has no more
// pages, so the output is one table, or one document, of every event.
func (e Env) siteHealthEvents(ctx context.Context, cmd *cli.Command) error {
	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	svc := sitesv1.NewSitesServiceClient(conn)
	events, err := listAll("site health events", func(token string) ([]*sitesv1.SiteHealthEvent, string, error) {
		resp, err := svc.ListSiteHealthEvents(ctx, sitesv1.ListSiteHealthEventsRequest_builder{
			SiteId:    &id,
			PageToken: &token,
		}.Build())
		return resp.GetEvents(), resp.GetNextPageToken(), err
	})
	if err != nil {
		return err
	}

	all := sitesv1.ListSiteHealthEventsResponse_builder{Events: events}.Build()
	return printResult(e.Stdout, cmd.String("output"), all, eventTable(events))
}

// confirmDelete reports whether to go ahead with deleting the kind named id:
// always with --yes, else only if the user answers the prompt. Without a
// terminal and without --yes it's an error, since nobody can answer.
func (e Env) confirmDelete(cmd *cli.Command, kind, id string) (bool, error) {
	if cmd.Bool("yes") {
		return true, nil
	}

	if !e.Interactive {
		return false, errors.New("refusing to delete without --yes when not on a terminal")
	}

	ok, err := e.confirm(fmt.Sprintf("Delete %s %q? [y/N] ", kind, id))
	if err != nil {
		return false, err
	}
	if !ok {
		if _, err := fmt.Fprintln(e.Stdout, "Aborted."); err != nil {
			return false, fmt.Errorf("writing to standard output: %w", err)
		}
	}

	return ok, nil
}

// confirm writes prompt and reports whether the next line of standard input
// is "y" or "yes" (any case). Anything else, including end of input, is no. A
// read error other than end of input is returned, never taken as a no.
func (e Env) confirm(prompt string) (bool, error) {
	if _, err := fmt.Fprint(e.Stdout, prompt); err != nil {
		return false, fmt.Errorf("writing the prompt: %w", err)
	}

	line, err := bufio.NewReader(e.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("reading the answer: %w", err)
	}

	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

// printSites prints resp as the -o format asks, or as a table of sites.
func (e Env) printSites(cmd *cli.Command, resp proto.Message, sites ...*sitesv1.Site) error {
	return printResult(e.Stdout, cmd.String("output"), resp, siteTable(sites))
}

// siteArg returns the site ID argument, which must be the only one.
func siteArg(cmd *cli.Command) (string, error) {
	if cmd.NArg() != 1 {
		return "", fmt.Errorf("expected exactly one site ID, got %d: use %s %s", cmd.NArg(), cmd.FullName(), cmd.ArgsUsage)
	}

	return cmd.Args().First(), nil
}

func siteTable(sites []*sitesv1.Site) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		_, _ = fmt.Fprintln(tw, "ID\tDESCRIPTION\tCREATED\tLAST CONTACT\tHEALTH")
		for _, s := range sites {
			created := ""
			if s.HasCreatedAt() {
				created = s.GetCreatedAt().AsTime().UTC().Format(time.RFC3339)
			}
			contact := "never"
			if s.HasLastContactTime() {
				contact = s.GetLastContactTime().AsTime().UTC().Format(time.RFC3339)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.GetId(), s.GetDescription(), created, contact,
				healthLabel(s.GetHealth().GetState()))
		}
	}
}
