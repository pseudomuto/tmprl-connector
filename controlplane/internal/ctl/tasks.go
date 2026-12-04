package ctl

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"

	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
)

// tasksCommand is the tasks group, for the caller's own account's site
// tasks. Unlike admin tasks it takes no account: the server uses the
// caller's, so users of any role can run it.
func (e Env) tasksCommand() *cli.Command {
	return &cli.Command{
		Name:  "tasks",
		Usage: "See the tasks run on your account's sites.",
		Commands: []*cli.Command{
			{
				Name:      "get",
				Usage:     "Show a task.",
				ArgsUsage: "<task-id>",
				Action:    e.getAccountTask,
			},
			{
				Name:  "list",
				Usage: "List your account's tasks, newest first.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "site", Usage: "Only list this site's tasks."},
					&cli.StringFlag{Name: "state", Usage: "Only list tasks in this state."},
				},
				Action: e.listAccountTasks,
			},
		},
	}
}

func (e Env) getAccountTask(ctx context.Context, cmd *cli.Command) error {
	id, err := taskArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := tasksv1.NewTasksServiceClient(conn).GetTask(ctx, tasksv1.GetTaskRequest_builder{Id: &id}.Build())
	if err != nil {
		return fmt.Errorf("getting task %q: %w", id, err)
	}

	return e.printTasks(cmd, resp, true, resp.GetTask())
}

// listAccountTasks follows next_page_token until the server has no more
// pages, so the output is one table, or one document, of every matching task.
func (e Env) listAccountTasks(ctx context.Context, cmd *cli.Command) error {
	state, err := parseState(cmd.String("state"))
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	svc := tasksv1.NewTasksServiceClient(conn)
	tasks, err := listAll("tasks", func(token string) ([]*tasksv1.Task, string, error) {
		req := tasksv1.ListTasksRequest_builder{PageToken: &token}
		if site := cmd.String("site"); site != "" {
			req.SiteId = &site
		}
		if state != tasksv1.State_STATE_UNSPECIFIED {
			req.State = &state
		}

		resp, err := svc.ListTasks(ctx, req.Build())
		return resp.GetTasks(), resp.GetNextPageToken(), err
	})
	if err != nil {
		return err
	}

	all := tasksv1.ListTasksResponse_builder{Tasks: tasks}.Build()
	return e.printTasks(cmd, all, false, tasks...)
}
