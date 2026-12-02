package ctl

import (
	"context"
	"fmt"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	callerv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
)

func (e Env) whoamiCommand() *cli.Command {
	return &cli.Command{
		Name:   "whoami",
		Usage:  "Show who the control plane thinks you are.",
		Action: e.whoami,
	}
}

func (e Env) whoami(ctx context.Context, cmd *cli.Command) error {
	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := callerv1.NewCallerServiceClient(conn).WhoAmI(ctx, callerv1.WhoAmIRequest_builder{}.Build())
	if err != nil {
		return fmt.Errorf("checking who you are: %w", err)
	}

	return printResult(e.Stdout, cmd.String("output"), resp, func(tw *tabwriter.Writer) {
		_, _ = fmt.Fprintln(tw, "ACCOUNT\tROLES\tEMAIL\tSUBJECT")
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
			resp.GetAccountId(), roleList(roleNames(resp.GetRoles())), resp.GetEmail(), resp.GetSubject())
	})
}
