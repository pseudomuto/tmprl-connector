package ctl_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	taskadminv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
)

const (
	taskID     = "6f1c7d7e-3b5a-4c1e-9d55-0a1b2c3d4e5f"
	taskHeader = "ID                                    SITE    KIND     STATE    REASON  CREATED\n"
	taskRow    = taskID + "  berlin  restart  BLOCKED          2026-03-04T05:06:07Z\n"
)

func testTask(state tasksv1.State) *tasksv1.Task {
	return tasksv1.Task_builder{
		Id:        new(taskID),
		AccountId: new("k3x9q"),
		SiteId:    new("berlin"),
		Kind:      new("restart"),
		State:     &state,
		CreatedAt: timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)),
	}.Build()
}

func TestAdminTasks(t *testing.T) {
	t.Parallel()

	t.Run("create sends the account, site, kind, params, and retention", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.Create.Respond(taskadminv1.CreateTaskResponse_builder{
			Task: testTask(tasksv1.State_STATE_BLOCKED),
		}.Build())

		out, _, err := h.run("admin", "tasks", "create", "--account", "k3x9q", "--site", "berlin",
			"--kind", "restart", "--params", `{"replicas": 3}`, "--retention", "48h")
		require.NoError(t, err)
		require.Equal(t, taskHeader+taskRow, out)

		reqs := h.TaskAdmin.Create.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "k3x9q", reqs[0].GetAccountId())
		require.Equal(t, "berlin", reqs[0].GetSiteId())
		require.Equal(t, "restart", reqs[0].GetKind())
		require.InEpsilon(t, 3.0, reqs[0].GetParams().GetFields()["replicas"].GetNumberValue(), 0.001)
		require.Equal(t, 48*time.Hour, reqs[0].GetRetention().AsDuration())
	})

	t.Run("create without params or retention leaves them unset", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.Create.Respond(taskadminv1.CreateTaskResponse_builder{
			Task: testTask(tasksv1.State_STATE_BLOCKED),
		}.Build())

		_, _, err := h.run("admin", "tasks", "create", "--account", "k3x9q", "--site", "berlin", "--kind", "restart")
		require.NoError(t, err)

		reqs := h.TaskAdmin.Create.Requests()
		require.Len(t, reqs, 1)
		require.False(t, reqs[0].HasParams())
		require.False(t, reqs[0].HasRetention())
	})

	for name, params := range map[string]string{
		"an array": `[1, 2]`,
		"a string": `"x"`,
		"null":     `null`,
		"not JSON": `{replicas`,
		"a number": `3`,
		"trailing": `{} {}`,
	} {
		t.Run("create rejects --params that is "+name+" before any request", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)

			_, _, err := h.run("admin", "tasks", "create", "--account", "k3x9q", "--site", "berlin",
				"--kind", "restart", "--params", params)
			require.ErrorContains(t, err, "--params")
			require.Empty(t, h.TaskAdmin.Create.Requests())
		})
	}

	t.Run("create rejects a bad --retention before any request", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "tasks", "create", "--account", "k3x9q", "--site", "berlin",
			"--kind", "restart", "--retention", "soon")
		require.ErrorContains(t, err, "--retention")
		require.Empty(t, h.TaskAdmin.Create.Requests())
	})

	t.Run("get sends the IDs and prints FINISHED and a cancelling state", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		task := testTask(tasksv1.State_STATE_RUNNING)
		task.SetCancelRequestedTime(timestamppb.New(time.Date(2026, 3, 4, 6, 0, 0, 0, time.UTC)))
		task.SetFinishedAt(timestamppb.New(time.Date(2026, 3, 4, 7, 8, 9, 0, time.UTC)))
		h.TaskAdmin.Get.Respond(taskadminv1.GetTaskResponse_builder{Task: task}.Build())

		out, _, err := h.run("admin", "tasks", "get", taskID, "--account", "k3x9q")
		require.NoError(t, err)
		require.Equal(t,
			"ID                                    SITE    KIND     STATE                 REASON  CREATED"+
				"               FINISHED\n"+
				taskID+"  berlin  restart  RUNNING (cancelling)          2026-03-04T05:06:07Z  2026-03-04T07:08:09Z\n",
			out)

		reqs := h.TaskAdmin.Get.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "k3x9q", reqs[0].GetAccountId())
		require.Equal(t, taskID, reqs[0].GetId())
	})

	t.Run("get prints a dash for an unfinished task", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.Get.Respond(taskadminv1.GetTaskResponse_builder{Task: testTask(tasksv1.State_STATE_PENDING)}.Build())

		out, _, err := h.run("admin", "tasks", "get", taskID, "--account", "k3x9q")
		require.NoError(t, err)
		require.Contains(t, out, "2026-03-04T05:06:07Z  -\n")
		require.NotContains(t, out, "cancelling")
	})

	t.Run("get without an ID says how to use it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "tasks", "get", "--account", "k3x9q")
		require.ErrorContains(t, err, "expected exactly one task ID")
		require.Empty(t, h.TaskAdmin.Get.Requests())
	})

	t.Run("get -o json includes the result", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		task := testTask(tasksv1.State_STATE_SUCCEEDED)
		result, err := structpb.NewStruct(map[string]any{"restarted": "yes"})
		require.NoError(t, err)
		task.SetResult(result)
		h.TaskAdmin.Get.Respond(taskadminv1.GetTaskResponse_builder{Task: task}.Build())

		out, _, err := h.run("admin", "tasks", "get", taskID, "--account", "k3x9q", "-o", "json")
		require.NoError(t, err)

		var resp taskadminv1.GetTaskResponse
		require.NoError(t, protojson.Unmarshal([]byte(out), &resp))
		require.Equal(t, "yes", resp.GetTask().GetResult().GetFields()["restarted"].GetStringValue())
	})

	t.Run("list follows every page and passes the site and state", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.List.RespondWith(func(r *taskadminv1.ListTasksRequest) (*taskadminv1.ListTasksResponse, error) {
			next := map[string]string{"": "tok-2", "tok-2": "tok-3"}[r.GetPageToken()]
			return taskadminv1.ListTasksResponse_builder{
				Tasks:         []*tasksv1.Task{testTask(tasksv1.State_STATE_BLOCKED)},
				NextPageToken: &next,
			}.Build(), nil
		})

		out, _, err := h.run("admin", "tasks", "list", "--account", "k3x9q", "--site", "berlin", "--state", "Blocked")
		require.NoError(t, err)
		require.Equal(t, taskHeader+taskRow+taskRow+taskRow, out)

		reqs := h.TaskAdmin.List.Requests()
		require.Len(t, reqs, 3)
		require.Equal(t, []string{"", "tok-2", "tok-3"},
			[]string{reqs[0].GetPageToken(), reqs[1].GetPageToken(), reqs[2].GetPageToken()})
		for _, r := range reqs {
			require.Equal(t, "k3x9q", r.GetAccountId())
			require.Equal(t, "berlin", r.GetSiteId())
			require.Equal(t, tasksv1.State_STATE_BLOCKED, r.GetState())
		}
	})

	t.Run("list without filters leaves the site and state unset", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.List.Respond(taskadminv1.ListTasksResponse_builder{}.Build())

		_, _, err := h.run("admin", "tasks", "list", "--account", "k3x9q")
		require.NoError(t, err)

		reqs := h.TaskAdmin.List.Requests()
		require.Len(t, reqs, 1)
		require.False(t, reqs[0].HasSiteId())
		require.Equal(t, tasksv1.State_STATE_UNSPECIFIED, reqs[0].GetState())
	})

	t.Run("list fails on a repeated page token", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.List.Respond(taskadminv1.ListTasksResponse_builder{
			Tasks:         []*tasksv1.Task{testTask(tasksv1.State_STATE_BLOCKED)},
			NextPageToken: new("again"),
		}.Build())

		_, _, err := h.run("admin", "tasks", "list", "--account", "k3x9q")
		require.ErrorContains(t, err, `the server returned the same page token "again" twice`)
		require.Len(t, h.TaskAdmin.List.Requests(), 2)
	})

	t.Run("list rejects an unknown state with the valid names and no request", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "tasks", "list", "--account", "k3x9q", "--state", "done")
		require.ErrorContains(t, err, `unknown state "done"`)
		require.ErrorContains(t, err, "blocked, pending, accepted, running, succeeded, failed, cancelled, expired")
		require.Empty(t, h.TaskAdmin.List.Requests())
	})

	t.Run("list rejects unspecified and STATE_ prefixed states before any request", func(t *testing.T) {
		t.Parallel()

		for _, state := range []string{"unspecified", "STATE_BLOCKED"} {
			h := newHarness(t)

			_, _, err := h.run("admin", "tasks", "list", "--account", "k3x9q", "--state", state)
			require.ErrorContains(t, err, "unknown state")
			require.Empty(t, h.TaskAdmin.List.Requests())
		}
	})

	t.Run("get labels an accepted task with a cancel requested as cancelling", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		task := testTask(tasksv1.State_STATE_ACCEPTED)
		task.SetCancelRequestedTime(timestamppb.New(time.Date(2026, 3, 4, 6, 0, 0, 0, time.UTC)))
		h.TaskAdmin.Get.Respond(taskadminv1.GetTaskResponse_builder{Task: task}.Build())

		out, _, err := h.run("admin", "tasks", "get", taskID, "--account", "k3x9q")
		require.NoError(t, err)
		require.Contains(t, out, "ACCEPTED (cancelling)")
	})

	t.Run("get shows no suffix for a terminal task with a cancel requested", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		task := testTask(tasksv1.State_STATE_CANCELLED)
		task.SetCancelRequestedTime(timestamppb.New(time.Date(2026, 3, 4, 6, 0, 0, 0, time.UTC)))
		h.TaskAdmin.Get.Respond(taskadminv1.GetTaskResponse_builder{Task: task}.Build())

		out, _, err := h.run("admin", "tasks", "get", taskID, "--account", "k3x9q")
		require.NoError(t, err)
		require.Contains(t, out, "CANCELLED")
		require.NotContains(t, out, "cancelling")
	})

	t.Run("cancel with --yes sends the request and prints the task", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.Cancel.Respond(taskadminv1.CancelTaskResponse_builder{
			Task: testTask(tasksv1.State_STATE_CANCELLED),
		}.Build())

		out, _, err := h.run("admin", "tasks", "cancel", taskID, "--account", "k3x9q", "--yes")
		require.NoError(t, err)
		require.Contains(t, out, "CANCELLED")
		require.NotContains(t, out, "[y/N]")

		reqs := h.TaskAdmin.Cancel.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "k3x9q", reqs[0].GetAccountId())
		require.Equal(t, taskID, reqs[0].GetId())
	})

	t.Run("cancel asks first and a yes cancels", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("y\n")
		h.TaskAdmin.Cancel.Respond(taskadminv1.CancelTaskResponse_builder{
			Task: testTask(tasksv1.State_STATE_CANCELLED),
		}.Build())

		out, _, err := h.run("admin", "tasks", "cancel", taskID, "--account", "k3x9q")
		require.NoError(t, err)
		require.Contains(t, out, `Cancel task "`+taskID+`"? [y/N] `)
		require.Len(t, h.TaskAdmin.Cancel.Requests(), 1)
	})

	t.Run("cancel does nothing unless the answer is yes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Interactive = true
		h.Stdin.WriteString("n\n")

		out, _, err := h.run("admin", "tasks", "cancel", taskID, "--account", "k3x9q")
		require.NoError(t, err)
		require.Contains(t, out, "Aborted.")
		require.Empty(t, h.TaskAdmin.Cancel.Requests())
	})

	t.Run("without a terminal cancel refuses without --yes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("admin", "tasks", "cancel", taskID, "--account", "k3x9q")
		require.EqualError(t, err, "refusing to cancel without --yes when not on a terminal")
		require.Empty(t, h.TaskAdmin.Cancel.Requests())
	})

	t.Run("kinds prints the kinds table", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.Kinds.Respond(taskadminv1.ListTaskKindsResponse_builder{
			Kinds: []*taskadminv1.TaskKind{
				taskadminv1.TaskKind_builder{
					Name:        new("restart"),
					Description: new("Restart a deployment."),
					Image:       new("example.com/restart:1"),
					Permissions: []*tasksv1.Permission{
						tasksv1.Permission_builder{
							Verb: new("patch"), Group: new("apps"), Resource: new("deployments"), Name: new("worker"),
						}.Build(),
						tasksv1.Permission_builder{Verb: new("list"), Group: new("core"), Resource: new("pods")}.Build(),
						tasksv1.Permission_builder{Verb: new("update"), Resource: new("secrets")}.Build(),
						tasksv1.Permission_builder{Verb: new("get"), Resource: new("secrets"), Name: new("token")}.Build(),
					},
				}.Build(),
			},
		}.Build())

		out, _, err := h.run("admin", "tasks", "kinds")
		require.NoError(t, err)
		require.Equal(t,
			"NAME     DESCRIPTION            IMAGE                  PERMISSIONS\n"+
				"restart  Restart a deployment.  example.com/restart:1  "+
				"patch apps/deployments/worker, list core/pods, update secrets, get secrets/token\n",
			out)
		require.Len(t, h.TaskAdmin.Kinds.Requests(), 1)
	})

	t.Run("an invalid --account fails before dialing", func(t *testing.T) {
		t.Parallel()

		for name, args := range map[string][]string{
			"create": {"create", "--site", "berlin", "--kind", "restart"},
			"get":    {"get", taskID},
			"list":   {"list"},
			"cancel": {"cancel", "--yes", taskID},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)

				_, _, err := h.run(append(append([]string{"admin", "tasks"}, args...), "--account", "Not_Valid!")...)
				require.ErrorContains(t, err, "invalid --account")
				require.Empty(t, h.Authorizations())
			})
		}
	})

	t.Run("a permission error says a global admin is needed", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.TaskAdmin.Cancel.Fail(codes.PermissionDenied, "global admin required")

		_, _, err := h.run("admin", "tasks", "cancel", taskID, "--account", "k3x9q", "--yes")
		require.Equal(t,
			"cancelling task \""+taskID+"\": PermissionDenied: global admin required\n"+
				"this needs a global admin; check `ctl whoami`",
			client.Describe(err))
	})
}
