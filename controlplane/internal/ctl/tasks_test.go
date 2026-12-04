package ctl_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

func TestTasks(t *testing.T) {
	t.Parallel()

	t.Run("get sends only the task ID and prints the FINISHED column", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Tasks.Get.Respond(tasksv1.GetTaskResponse_builder{Task: testTask(tasksv1.State_STATE_PENDING)}.Build())

		out, _, err := h.run("tasks", "get", taskID)
		require.NoError(t, err)
		require.Equal(t,
			"ID                                    SITE    KIND     STATE    REASON  CREATED               FINISHED\n"+
				taskID+"  berlin  restart  PENDING          2026-03-04T05:06:07Z  -\n",
			out)

		reqs := h.Tasks.Get.Requests()
		require.Len(t, reqs, 1)
		require.Equal(t, taskID, reqs[0].GetId())
		require.Empty(t, h.TaskAdmin.Get.Requests())
	})

	t.Run("get without an ID says how to use it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("tasks", "get")
		require.ErrorContains(t, err, "expected exactly one task ID")
		require.Empty(t, h.Tasks.Get.Requests())
	})

	t.Run("get -o json prints the response", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Tasks.Get.Respond(tasksv1.GetTaskResponse_builder{Task: testTask(tasksv1.State_STATE_SUCCEEDED)}.Build())

		out, _, err := h.run("tasks", "get", taskID, "-o", "json")
		require.NoError(t, err)

		var doc struct {
			Task struct{ State string }
		}
		require.NoError(t, json.Unmarshal([]byte(out), &doc))
		require.Equal(t, "STATE_SUCCEEDED", doc.Task.State)
	})

	t.Run("get wraps the error with the task", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Tasks.Get.Fail(codes.NotFound, "no such task")

		_, _, err := h.run("tasks", "get", taskID)
		require.Equal(t, "getting task \""+taskID+"\": NotFound: no such task", client.Describe(err))
	})

	t.Run("list follows every page and passes the site and state", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Tasks.List.RespondWith(func(r *tasksv1.ListTasksRequest) (*tasksv1.ListTasksResponse, error) {
			next := map[string]string{"": "tok-2", "tok-2": "tok-3"}[r.GetPageToken()]
			return tasksv1.ListTasksResponse_builder{
				Tasks:         []*tasksv1.Task{testTask(tasksv1.State_STATE_BLOCKED)},
				NextPageToken: &next,
			}.Build(), nil
		})

		out, _, err := h.run("tasks", "list", "--site", "berlin", "--state", "BLOCKED")
		require.NoError(t, err)
		require.Equal(t, taskHeader+taskRow+taskRow+taskRow, out)

		reqs := h.Tasks.List.Requests()
		require.Len(t, reqs, 3)
		require.Equal(t, []string{"", "tok-2", "tok-3"},
			[]string{reqs[0].GetPageToken(), reqs[1].GetPageToken(), reqs[2].GetPageToken()})
		for _, r := range reqs {
			require.Equal(t, "berlin", r.GetSiteId())
			require.Equal(t, tasksv1.State_STATE_BLOCKED, r.GetState())
		}
		require.Empty(t, h.TaskAdmin.List.Requests())
	})

	t.Run("list without filters leaves the site and state unset", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Tasks.List.Respond(tasksv1.ListTasksResponse_builder{}.Build())

		_, _, err := h.run("tasks", "list")
		require.NoError(t, err)

		reqs := h.Tasks.List.Requests()
		require.Len(t, reqs, 1)
		require.False(t, reqs[0].HasSiteId())
		require.Equal(t, tasksv1.State_STATE_UNSPECIFIED, reqs[0].GetState())
	})

	t.Run("list fails on a repeated page token", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Tasks.List.Respond(tasksv1.ListTasksResponse_builder{
			Tasks:         []*tasksv1.Task{testTask(tasksv1.State_STATE_BLOCKED)},
			NextPageToken: new("again"),
		}.Build())

		_, _, err := h.run("tasks", "list")
		require.ErrorContains(t, err, `the server returned the same page token "again" twice`)
		require.Len(t, h.Tasks.List.Requests(), 2)
	})

	t.Run("list accepts a state in any case", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.Tasks.List.Respond(tasksv1.ListTasksResponse_builder{}.Build())

		_, _, err := h.run("tasks", "list", "--state", "Cancelled")
		require.NoError(t, err)
		require.Equal(t, tasksv1.State_STATE_CANCELLED, h.Tasks.List.Requests()[0].GetState())
	})

	t.Run("list rejects an unknown state with the valid names and no request", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)

		_, _, err := h.run("tasks", "list", "--state", "done")
		require.ErrorContains(t, err, `unknown state "done"`)
		require.ErrorContains(t, err, "blocked")
		require.Empty(t, h.Tasks.List.Requests())
	})

	t.Run("a global admin's context still calls only the tasks service with no account", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		require.NoError(t, config.Update(h.ConfigPath, func(f *config.File) error {
			c, err := f.Get(f.CurrentContext)
			require.NoError(t, err)
			c.Roles = []string{"ROLE_GLOBAL_ADMIN", "ROLE_ADMIN"}
			f.Put(*c)
			return nil
		}))
		h.Tasks.Get.Respond(tasksv1.GetTaskResponse_builder{Task: testTask(tasksv1.State_STATE_PENDING)}.Build())
		h.Tasks.List.Respond(tasksv1.ListTasksResponse_builder{}.Build())

		_, _, err := h.run("tasks", "get", taskID)
		require.NoError(t, err)
		_, _, err = h.run("tasks", "list")
		require.NoError(t, err)

		require.Len(t, h.Tasks.Get.Requests(), 1)
		require.Len(t, h.Tasks.List.Requests(), 1)
		require.Empty(t, h.TaskAdmin.Get.Requests())
		require.Empty(t, h.TaskAdmin.List.Requests())
	})
}
