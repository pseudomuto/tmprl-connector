package ctl

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	siteadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
)

var (
	// healthStateNames lists the names --state accepts for site health, in
	// the enum's order.
	healthStateNames = func() []string {
		nums := slices.Sorted(maps.Keys(sitesv1.HealthState_name))

		var names []string
		for _, n := range nums {
			if sitesv1.HealthState(n) == sitesv1.HealthState_HEALTH_STATE_UNSPECIFIED {
				continue
			}
			names = append(names, strings.ToLower(strings.TrimPrefix(sitesv1.HealthState_name[n], healthStatePrefix)))
		}
		return names
	}()

	// healthStateUsage is the admin sites health --state flag's usage text.
	healthStateUsage = "Only list sites in this state: " + strings.Join(healthStateNames, ", ") +
		". A site not heard from in over three minutes is unknown."
)

// adminSitesCommand is the admin sites group, for any account's sites and
// their health.
func (e Env) adminSitesCommand() *cli.Command {
	account := func(flags ...cli.Flag) []cli.Flag {
		return append([]cli.Flag{
			&cli.StringFlag{Name: "account", Usage: "The ID of the account that owns the site.", Required: true},
		}, flags...)
	}

	return &cli.Command{
		Name:  "sites",
		Usage: "Read any account's sites and their health.",
		Commands: []*cli.Command{
			{
				Name:   "list",
				Usage:  "List an account's sites.",
				Flags:  account(),
				Action: e.adminListSites,
			},
			{
				Name:      "get",
				Usage:     "Show a site.",
				ArgsUsage: "<id>",
				Flags:     account(),
				Action:    e.adminGetSite,
			},
			{
				Name:      "events",
				Usage:     "List the changes to a site's health, newest first.",
				ArgsUsage: "<id>",
				Flags:     account(),
				Action:    e.adminSiteHealthEvents,
			},
			{
				Name:  "health",
				Usage: "List every account's monitored sites and their health.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "state", Usage: healthStateUsage},
				},
				Action: e.adminSiteHealth,
			},
		},
	}
}

func (e Env) adminListSites(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := siteadminv1.NewSiteAdminServiceClient(conn).ListSites(ctx, siteadminv1.ListSitesRequest_builder{
		AccountId: &account,
	}.Build())
	if err != nil {
		return fmt.Errorf("listing sites: %w", err)
	}

	return e.printSites(cmd, resp, resp.GetSites()...)
}

func (e Env) adminGetSite(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := siteadminv1.NewSiteAdminServiceClient(conn).GetSite(ctx, siteadminv1.GetSiteRequest_builder{
		AccountId: &account,
		Id:        &id,
	}.Build())
	if err != nil {
		return fmt.Errorf("getting site %q: %w", id, err)
	}

	return e.printSites(cmd, resp, resp.GetSite())
}

// adminSiteHealthEvents follows next_page_token until the server has no
// more pages, so the output is one table, or one document, of every event.
func (e Env) adminSiteHealthEvents(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	svc := siteadminv1.NewSiteAdminServiceClient(conn)
	events, err := listAll("site health events", func(token string) ([]*sitesv1.SiteHealthEvent, string, error) {
		resp, err := svc.ListSiteHealthEvents(ctx, siteadminv1.ListSiteHealthEventsRequest_builder{
			AccountId: &account,
			SiteId:    &id,
			PageToken: &token,
		}.Build())
		return resp.GetEvents(), resp.GetNextPageToken(), err
	})
	if err != nil {
		return err
	}

	all := siteadminv1.ListSiteHealthEventsResponse_builder{Events: events}.Build()
	return printResult(e.Stdout, cmd.String("output"), all, eventTable(events))
}

// adminSiteHealth follows next_page_token until the server has no more
// pages, so the output is one table, or one document, of every site.
func (e Env) adminSiteHealth(ctx context.Context, cmd *cli.Command) error {
	state, err := parseHealthState(cmd.String("state"))
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	svc := siteadminv1.NewSiteAdminServiceClient(conn)
	entries, err := listAll("site health", func(token string) ([]*siteadminv1.ListSiteHealthResponse_Entry, string, error) {
		req := siteadminv1.ListSiteHealthRequest_builder{PageToken: &token}
		if state != sitesv1.HealthState_HEALTH_STATE_UNSPECIFIED {
			req.State = &state
		}

		resp, err := svc.ListSiteHealth(ctx, req.Build())
		return resp.GetEntries(), resp.GetNextPageToken(), err
	})
	if err != nil {
		return err
	}

	all := siteadminv1.ListSiteHealthResponse_builder{Entries: entries}.Build()
	return printResult(e.Stdout, cmd.String("output"), all, siteHealthTable(entries))
}

// parseHealthState returns the site health state a --state value names,
// ignoring case. An empty value is no filter (HEALTH_STATE_UNSPECIFIED);
// anything else that isn't a state's name is an error listing the valid
// names.
func parseHealthState(s string) (sitesv1.HealthState, error) {
	if s == "" {
		return sitesv1.HealthState_HEALTH_STATE_UNSPECIFIED, nil
	}

	if n, ok := sitesv1.HealthState_value[healthStatePrefix+strings.ToUpper(s)]; ok &&
		sitesv1.HealthState(n) != sitesv1.HealthState_HEALTH_STATE_UNSPECIFIED {
		return sitesv1.HealthState(n), nil
	}

	return sitesv1.HealthState_HEALTH_STATE_UNSPECIFIED, fmt.Errorf(
		"unknown state %q for --state: use one of %s", s, strings.Join(healthStateNames, ", "))
}

// siteHealthTable returns the table of every account's monitored sites.
func siteHealthTable(entries []*siteadminv1.ListSiteHealthResponse_Entry) func(*tabwriter.Writer) {
	return func(tw *tabwriter.Writer) {
		_, _ = fmt.Fprintln(tw, "ACCOUNT\tSITE\tHEALTH\tCHANGED\tLAST CONTACT")
		for _, en := range entries {
			s := en.GetSite()
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", en.GetAccountId(), s.GetId(),
				healthLabel(s.GetHealth().GetState()), formatTime(s.GetHealth().GetChangedTime(), "-"),
				formatTime(s.GetLastContactTime(), "never"))
		}
	}
}
