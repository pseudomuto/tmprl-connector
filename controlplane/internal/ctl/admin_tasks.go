package ctl

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/urfave/cli/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"

	taskadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
)

// adminTasksCommand is the admin tasks group, for any account's site tasks.
func (e Env) adminTasksCommand() *cli.Command {
	account := func(flags ...cli.Flag) []cli.Flag {
		return append([]cli.Flag{
			&cli.StringFlag{Name: "account", Usage: "The ID of the account that owns the task.", Required: true},
		}, flags...)
	}

	return &cli.Command{
		Name:  "tasks",
		Usage: "Run and manage tasks on any account's sites.",
		Commands: []*cli.Command{
			{
				Name:  "create",
				Usage: "Create a task for a site.",
				Flags: account(
					&cli.StringFlag{Name: "site", Usage: "The ID of the site that runs the task.", Required: true},
					&cli.StringFlag{Name: "kind", Usage: "The task's kind (see ctl admin tasks kinds).", Required: true},
					&cli.StringFlag{Name: "params", Usage: "The kind's parameters, as a JSON object."},
					&cli.StringFlag{Name: "retention", Usage: "How long to keep the task once it's done, such as 72h."},
				),
				Action: e.createTask,
			},
			{
				Name:      "get",
				Usage:     "Show a task.",
				ArgsUsage: "<task-id>",
				Flags:     account(),
				Action:    e.getTask,
			},
			{
				Name:  "list",
				Usage: "List an account's tasks, newest first.",
				Flags: account(
					&cli.StringFlag{Name: "site", Usage: "Only list this site's tasks."},
					&cli.StringFlag{Name: "state", Usage: stateUsage},
				),
				Action: e.listTasks,
			},
			{
				Name:      "cancel",
				Usage:     "Cancel a task, stopping its Job if it's running.",
				ArgsUsage: "<task-id>",
				Flags: account(
					&cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "Cancel without asking."},
				),
				Action: e.cancelTask,
			},
			{
				Name:   "kinds",
				Usage:  "List the kinds of task that can be created.",
				Action: e.listTaskKinds,
			},
		},
	}
}

func (e Env) createTask(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	params, err := parseParams(cmd.String("params"))
	if err != nil {
		return err
	}

	retention, err := parseRetention(cmd.String("retention"))
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	kind := cmd.String("kind")
	resp, err := taskadminv1.NewTaskAdminServiceClient(conn).CreateTask(ctx, taskadminv1.CreateTaskRequest_builder{
		AccountId: &account,
		SiteId:    new(cmd.String("site")),
		Kind:      &kind,
		Params:    params,
		Retention: retention,
	}.Build())
	if err != nil {
		return fmt.Errorf("creating %s task: %w", kind, err)
	}

	return e.printTasks(cmd, resp, false, resp.GetTask())
}

func (e Env) getTask(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	id, err := taskArg(cmd)
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := taskadminv1.NewTaskAdminServiceClient(conn).GetTask(ctx, taskadminv1.GetTaskRequest_builder{
		AccountId: &account,
		Id:        &id,
	}.Build())
	if err != nil {
		return fmt.Errorf("getting task %q: %w", id, err)
	}

	return e.printTasks(cmd, resp, true, resp.GetTask())
}

// listTasks follows next_page_token until the server has no more pages, so
// the output is one table, or one document, of every matching task.
func (e Env) listTasks(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	state, err := parseState(cmd.String("state"))
	if err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	svc := taskadminv1.NewTaskAdminServiceClient(conn)
	tasks, err := listAll("tasks", func(token string) ([]*tasksv1.Task, string, error) {
		req := taskadminv1.ListTasksRequest_builder{
			AccountId: &account,
			PageToken: &token,
		}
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

	all := taskadminv1.ListTasksResponse_builder{Tasks: tasks}.Build()
	return e.printTasks(cmd, all, false, tasks...)
}

func (e Env) cancelTask(ctx context.Context, cmd *cli.Command) error {
	account, err := accountFlag(cmd)
	if err != nil {
		return err
	}

	id, err := taskArg(cmd)
	if err != nil {
		return err
	}

	if ok, err := e.confirmCancel(cmd, id); err != nil || !ok {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := taskadminv1.NewTaskAdminServiceClient(conn).CancelTask(ctx, taskadminv1.CancelTaskRequest_builder{
		AccountId: &account,
		Id:        &id,
	}.Build())
	if err != nil {
		return fmt.Errorf("cancelling task %q: %w", id, err)
	}

	return e.printTasks(cmd, resp, false, resp.GetTask())
}

func (e Env) listTaskKinds(ctx context.Context, cmd *cli.Command) error {
	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := taskadminv1.NewTaskAdminServiceClient(conn).
		ListTaskKinds(ctx, taskadminv1.ListTaskKindsRequest_builder{}.Build())
	if err != nil {
		return fmt.Errorf("listing task kinds: %w", err)
	}

	return printResult(e.Stdout, cmd.String("output"), resp, kindTable(resp.GetKinds()))
}

// confirmCancel reports whether to go ahead with cancelling task id: always
// with --yes, else only if the user answers the prompt. Without a terminal
// and without --yes it's an error, since nobody can answer.
func (e Env) confirmCancel(cmd *cli.Command, id string) (bool, error) {
	if cmd.Bool("yes") {
		return true, nil
	}

	if !e.Interactive {
		return false, errors.New("refusing to cancel without --yes when not on a terminal")
	}

	ok, err := e.confirm(fmt.Sprintf("Cancel task %q? [y/N] ", id))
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

// printTasks prints resp as the -o format asks, or as a table of tasks (with
// the FINISHED column if finished).
func (e Env) printTasks(cmd *cli.Command, resp proto.Message, finished bool, tasks ...*tasksv1.Task) error {
	return printResult(e.Stdout, cmd.String("output"), resp, taskTable(tasks, finished))
}

// taskArg returns the task ID argument, which must be the only one.
func taskArg(cmd *cli.Command) (string, error) {
	if cmd.NArg() != 1 {
		return "", fmt.Errorf("expected exactly one task ID, got %d: use %s %s", cmd.NArg(), cmd.FullName(), cmd.ArgsUsage)
	}

	return cmd.Args().First(), nil
}

// parseParams returns the JSON object in s as a Struct, nil for an empty s.
// Anything else (an array, a scalar, null, trailing text) is an error.
func parseParams(s string) (*structpb.Struct, error) {
	if s == "" {
		return nil, nil
	}

	params := &structpb.Struct{}
	if err := protojson.Unmarshal([]byte(s), params); err != nil {
		return nil, fmt.Errorf("--params must be a JSON object: %w", err)
	}

	return params, nil
}

// parseRetention returns the duration in s, nil for an empty s.
func parseRetention(s string) (*durationpb.Duration, error) {
	if s == "" {
		return nil, nil
	}

	d, err := time.ParseDuration(s)
	if err != nil {
		return nil, fmt.Errorf("--retention must be a duration such as 72h: %w", err)
	}

	return durationpb.New(d), nil
}
