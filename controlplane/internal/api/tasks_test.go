package api_test

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
)

// The task state machine is tested in store, and kinds and their params in
// tasks. These tests check that the control plane serves tasks to global
// admins for any account, and to an account's users for their own, and maps
// failures to the status codes the protos promise.

// noopImage is the image testRegistry runs noop tasks in.
var noopImage = "registry.example.com/noop@sha256:" + strings.Repeat("a", 64)

type (
	// taskCall is one call to fakeTaskWorkflows.Start or Nudge.
	taskCall struct{ accountID, taskID string }

	// fakeTaskWorkflows records Start and Nudge calls, returning startErr and
	// nudgeErr from them.
	fakeTaskWorkflows struct {
		startErr, nudgeErr error

		// blockStart makes Start wait for its context to end, like the
		// lazy Temporal client does when Temporal is down, and return its
		// error.
		blockStart bool

		mu      sync.Mutex
		started []taskCall
		nudged  []taskCall

		// nudgedLive records, per Nudge call, whether its context was
		// still live when it was made.
		nudgedLive []bool
	}

	// tasksServer is a running control plane with clients for both task
	// services.
	tasksServer struct {
		cfg         api.Config
		databaseURL string
		broker      *servertest.Broker
		workflows   *fakeTaskWorkflows
		admin       taskadmin.TaskAdminServiceClient
		tasks       tasksv1.TasksServiceClient

		// globalAdmin is authenticated as a global admin (subject op).
		globalAdmin context.Context
	}
)

func TestServerCreatesTasks(t *testing.T) {
	t.Parallel()

	t.Run("a global admin creates a blocked task and starts its workflow", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")

		resp, err := ts.admin.CreateTask(ts.globalAdmin, taskadmin.CreateTaskRequest_builder{
			AccountId: new(acmeAccountID),
			SiteId:    new("edge-1"),
			Kind:      new("noop"),
			Retention: durationpb.New(2 * time.Hour),
		}.Build())
		require.NoError(t, err)

		task := resp.GetTask()
		require.Equal(t, acmeAccountID, task.GetAccountId())
		require.Equal(t, "edge-1", task.GetSiteId())
		require.Equal(t, "noop", task.GetKind())
		require.Equal(t, tasksv1.State_STATE_BLOCKED, task.GetState())
		require.Equal(t, "not yet scheduled", task.GetStateReason())
		require.Equal(t, "op", task.GetCreatedBy())
		require.Equal(t, "op@platform.example.com", task.GetCreatedByEmail())
		require.Equal(t, []string{noopImage}, task.GetImages())
		require.Len(t, task.GetPermissions(), 1)
		require.Equal(t, "update", task.GetPermissions()[0].GetVerb())
		require.Equal(t, "secrets", task.GetPermissions()[0].GetResource())
		require.Equal(t, "Job", task.GetManifest().GetFields()["kind"].GetStringValue())
		require.True(t, task.HasParams())
		require.Equal(t, 2*time.Hour, task.GetRetention().AsDuration())
		require.True(t, task.HasCreatedAt())
		require.False(t, task.HasFinishedAt())

		require.Equal(t, []taskCall{{accountID: acmeAccountID, taskID: task.GetId()}}, ts.workflows.startCalls())
	})

	t.Run("a task without retention leaves it unset", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")

		task := ts.createTask(t, acmeAccountID, "edge-1")
		require.False(t, task.HasRetention())
	})

	t.Run("a failed start fails the task and is unavailable", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{startErr: errors.New("temporal is down")})
		ts.createSite(t, acmeAccountID, "edge-1")

		_, err := ts.admin.CreateTask(ts.globalAdmin, taskadmin.CreateTaskRequest_builder{
			AccountId: new(acmeAccountID), SiteId: new("edge-1"), Kind: new("noop"),
		}.Build())
		require.Equal(t, codes.Unavailable, status.Code(err), "error: %v", err)
		require.Equal(t, "couldn't schedule the task, try again", status.Convert(err).Message())

		starts := ts.workflows.startCalls()
		require.Len(t, starts, 1)
		got, err := ts.admin.GetTask(ts.globalAdmin, taskadmin.GetTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(starts[0].taskID),
		}.Build())
		require.NoError(t, err)
		require.Equal(t, tasksv1.State_STATE_FAILED, got.GetTask().GetState())
		require.Equal(t, "couldn't schedule the task", got.GetTask().GetStateReason())
		require.True(t, got.GetTask().HasFinishedAt())
	})

	t.Run("a start that times out still fails the task", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{blockStart: true})
		ts.createSite(t, acmeAccountID, "edge-1")

		_, err := ts.admin.CreateTask(ts.globalAdmin, taskadmin.CreateTaskRequest_builder{
			AccountId: new(acmeAccountID), SiteId: new("edge-1"), Kind: new("noop"),
		}.Build())
		require.Equal(t, codes.Unavailable, status.Code(err), "error: %v", err)

		starts := ts.workflows.startCalls()
		require.Len(t, starts, 1)
		got, err := ts.admin.GetTask(ts.globalAdmin, taskadmin.GetTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(starts[0].taskID),
		}.Build())
		require.NoError(t, err)
		require.Equal(t, tasksv1.State_STATE_FAILED, got.GetTask().GetState())
		require.Equal(t, "couldn't schedule the task", got.GetTask().GetStateReason())
	})

	t.Run("rejected requests", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		params, err := structpb.NewStruct(map[string]any{"x": 1})
		require.NoError(t, err)

		tests := []struct {
			name     string
			req      *taskadmin.CreateTaskRequest
			wantCode codes.Code
			wantMsg  string
		}{
			{
				name: "an unknown site is not found",
				req: taskadmin.CreateTaskRequest_builder{
					AccountId: new(acmeAccountID), SiteId: new("nope"), Kind: new("noop"),
				}.Build(),
				wantCode: codes.NotFound,
				wantMsg:  "site not found",
			},
			{
				name: "an unknown account is not found",
				req: taskadmin.CreateTaskRequest_builder{
					AccountId: new("globex"), SiteId: new("edge-1"), Kind: new("noop"),
				}.Build(),
				wantCode: codes.NotFound,
				wantMsg:  "site not found",
			},
			{
				name: "an unknown kind is an invalid argument",
				req: taskadmin.CreateTaskRequest_builder{
					AccountId: new(acmeAccountID), SiteId: new("edge-1"), Kind: new("nope"),
				}.Build(),
				wantCode: codes.InvalidArgument,
				wantMsg:  "nope",
			},
			{
				name: "params the kind rejects are an invalid argument naming them",
				req: taskadmin.CreateTaskRequest_builder{
					AccountId: new(acmeAccountID), SiteId: new("edge-1"), Kind: new("noop"), Params: params,
				}.Build(),
				wantCode: codes.InvalidArgument,
				wantMsg:  `"x"`,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := ts.admin.CreateTask(ts.globalAdmin, tt.req)
				require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
				require.Contains(t, status.Convert(err).Message(), tt.wantMsg)
			})
		}

		require.Empty(t, ts.workflows.startCalls(), "no rejected request starts a workflow")
	})

	t.Run("a kind without an image is a failed precondition", func(t *testing.T) {
		t.Parallel()

		registry, err := tasks.NewRegistry(nil, tasks.Builtin())
		require.NoError(t, err)
		ts := newTasksServerWith(t, &fakeTaskWorkflows{}, registry)
		ts.createSite(t, acmeAccountID, "edge-1")

		_, err = ts.admin.CreateTask(ts.globalAdmin, taskadmin.CreateTaskRequest_builder{
			AccountId: new(acmeAccountID), SiteId: new("edge-1"), Kind: new("noop"),
		}.Build())
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "error: %v", err)
	})

	t.Run("a deleted account is a failed precondition", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		_, err := ts.cfg.Store.DeleteAccount(t.Context(), acmeAccountID)
		require.NoError(t, err)

		_, err = ts.admin.CreateTask(ts.globalAdmin, taskadmin.CreateTaskRequest_builder{
			AccountId: new(acmeAccountID), SiteId: new("edge-1"), Kind: new("noop"),
		}.Build())
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "error: %v", err)
	})
}

func TestServerRequiresAGlobalAdminForTaskAdmin(t *testing.T) {
	t.Parallel()

	ts := newTasksServer(t, &fakeTaskWorkflows{})
	ts.createSite(t, acmeAccountID, "edge-1")
	task := ts.createTask(t, acmeAccountID, "edge-1")

	callers := map[string]context.Context{
		"an acmeco account admin":          servertest.TokenContext(t, ts.broker.AccountAdmin(t)),
		"a member of the platform account": ts.platformMember(t),
	}
	calls := map[string]func(context.Context) error{
		"CreateTask": func(ctx context.Context) error {
			_, err := ts.admin.CreateTask(ctx, taskadmin.CreateTaskRequest_builder{
				AccountId: new(acmeAccountID), SiteId: new("edge-1"), Kind: new("noop"),
			}.Build())
			return err
		},
		"GetTask": func(ctx context.Context) error {
			_, err := ts.admin.GetTask(ctx, taskadmin.GetTaskRequest_builder{
				AccountId: new(acmeAccountID), Id: new(task.GetId()),
			}.Build())
			return err
		},
		"ListTasks": func(ctx context.Context) error {
			_, err := ts.admin.ListTasks(ctx, taskadmin.ListTasksRequest_builder{AccountId: new(acmeAccountID)}.Build())
			return err
		},
		"CancelTask": func(ctx context.Context) error {
			_, err := ts.admin.CancelTask(ctx, taskadmin.CancelTaskRequest_builder{
				AccountId: new(acmeAccountID), Id: new(task.GetId()),
			}.Build())
			return err
		},
		"ListTaskKinds": func(ctx context.Context) error {
			_, err := ts.admin.ListTaskKinds(ctx, taskadmin.ListTaskKindsRequest_builder{}.Build())
			return err
		},
	}

	for who, ctx := range callers {
		for name, call := range calls {
			err := call(ctx)
			require.Equal(t, codes.PermissionDenied, status.Code(err), "%s calling %s: %v", who, name, err)
		}
	}

	got, err := ts.admin.GetTask(ts.globalAdmin, taskadmin.GetTaskRequest_builder{
		AccountId: new(acmeAccountID), Id: new(task.GetId()),
	}.Build())
	require.NoError(t, err)
	require.Equal(t, tasksv1.State_STATE_BLOCKED, got.GetTask().GetState(), "a denied cancel changed nothing")
}

func TestServerCancelsTasks(t *testing.T) {
	t.Parallel()

	t.Run("it cancels the task and nudges its workflow", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		task := ts.createTask(t, acmeAccountID, "edge-1")
		cancel := func() (*taskadmin.CancelTaskResponse, error) {
			return ts.admin.CancelTask(ts.globalAdmin, taskadmin.CancelTaskRequest_builder{
				AccountId: new(acmeAccountID), Id: new(task.GetId()),
			}.Build())
		}

		resp, err := cancel()
		require.NoError(t, err)
		require.Equal(t, tasksv1.State_STATE_CANCELLED, resp.GetTask().GetState())
		require.True(t, resp.GetTask().HasFinishedAt())
		require.Equal(t, []taskCall{{accountID: acmeAccountID, taskID: task.GetId()}}, ts.workflows.nudgeCalls())

		_, err = cancel()
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "a second cancel: %v", err)
		require.Equal(t, "task can no longer be cancelled", status.Convert(err).Message())
	})

	t.Run("a nudge failure still returns the cancelled task", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{nudgeErr: errors.New("temporal is down")})
		ts.createSite(t, acmeAccountID, "edge-1")
		task := ts.createTask(t, acmeAccountID, "edge-1")

		resp, err := ts.admin.CancelTask(ts.globalAdmin, taskadmin.CancelTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(task.GetId()),
		}.Build())
		require.NoError(t, err)
		require.Equal(t, tasksv1.State_STATE_CANCELLED, resp.GetTask().GetState())
		require.Len(t, ts.workflows.nudgeCalls(), 1)
	})

	t.Run("another account's task is not found", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		task := ts.createTask(t, acmeAccountID, "edge-1")

		_, err := ts.admin.CancelTask(ts.globalAdmin, taskadmin.CancelTaskRequest_builder{
			AccountId: new(identity.PlatformAccountID), Id: new(task.GetId()),
		}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
		require.Equal(t, "task not found", status.Convert(err).Message())
		require.Empty(t, ts.workflows.nudgeCalls())
	})
}

func TestServerShowsReportsAndCancelsDeliveredTasks(t *testing.T) {
	t.Parallel()

	t.Run("cancelling a running task requests cancellation and keeps the time", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		task := ts.createTask(t, acmeAccountID, "edge-1")
		ts.report(t, task, "edge-1", store.TaskAccepted, store.TaskRunning)
		cancel := func() *tasksv1.Task {
			resp, err := ts.admin.CancelTask(ts.globalAdmin, taskadmin.CancelTaskRequest_builder{
				AccountId: new(acmeAccountID), Id: new(task.GetId()),
			}.Build())
			require.NoError(t, err)
			return resp.GetTask()
		}

		first := cancel()
		require.Equal(t, tasksv1.State_STATE_RUNNING, first.GetState())
		require.True(t, first.HasCancelRequestedTime())
		require.False(t, first.HasFinishedAt())

		second := cancel()
		require.Equal(t, tasksv1.State_STATE_RUNNING, second.GetState())
		require.True(t, proto.Equal(first.GetCancelRequestedTime(), second.GetCancelRequestedTime()))
	})

	t.Run("a task without a report has no result or cancel time", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		task := ts.createTask(t, acmeAccountID, "edge-1")

		require.False(t, task.HasResult())
		require.False(t, task.HasCancelRequestedTime())
	})

	t.Run("both services return a succeeded task's result", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		task := ts.createTask(t, acmeAccountID, "edge-1")
		ts.report(t, task, "edge-1", store.TaskAccepted, store.TaskRunning)
		_, err := ts.cfg.Store.ReportTask(t.Context(), acmeAccountID, task.GetId(), "edge-1", store.TaskReport{
			State: store.TaskSucceeded, Result: []byte(`{"rows": 3}`),
		})
		require.NoError(t, err)

		want, err := structpb.NewStruct(map[string]any{"rows": 3})
		require.NoError(t, err)

		adminResp, err := ts.admin.GetTask(ts.globalAdmin, taskadmin.GetTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(task.GetId()),
		}.Build())
		require.NoError(t, err)
		require.True(t, proto.Equal(want, adminResp.GetTask().GetResult()))

		member := servertest.TokenContext(t, ts.broker.AccountUser(t))
		userResp, err := ts.tasks.GetTask(member, tasksv1.GetTaskRequest_builder{Id: new(task.GetId())}.Build())
		require.NoError(t, err)
		require.True(t, proto.Equal(want, userResp.GetTask().GetResult()))
		require.Equal(t, tasksv1.State_STATE_SUCCEEDED, userResp.GetTask().GetState())
	})

	t.Run("cancelling a succeeded task is a failed precondition", func(t *testing.T) {
		t.Parallel()

		ts := newTasksServer(t, &fakeTaskWorkflows{})
		ts.createSite(t, acmeAccountID, "edge-1")
		task := ts.createTask(t, acmeAccountID, "edge-1")
		ts.report(t, task, "edge-1", store.TaskAccepted, store.TaskRunning, store.TaskSucceeded)

		_, err := ts.admin.CancelTask(ts.globalAdmin, taskadmin.CancelTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(task.GetId()),
		}.Build())
		require.Equal(t, codes.FailedPrecondition, status.Code(err), "error: %v", err)
	})
}

func TestServerFailsClosedOnAnUnreadableResult(t *testing.T) {
	t.Parallel()

	// The store refuses results the API can't convert, so this writes one
	// the way only a bug or a hand edit could.
	ts := newTasksServer(t, &fakeTaskWorkflows{})
	ts.createSite(t, acmeAccountID, "edge-1")
	bad := ts.createTask(t, acmeAccountID, "edge-1")
	ts.report(t, bad, "edge-1", store.TaskAccepted, store.TaskRunning, store.TaskSucceeded)
	ts.setResult(t, bad, `{"n":1e400}`)
	newer := ts.createTask(t, acmeAccountID, "edge-1")

	member := servertest.TokenContext(t, ts.broker.AccountUser(t))
	requireReadFailed := func(t *testing.T, err error) {
		t.Helper()

		require.Equal(t, codes.Internal, status.Code(err), "error: %v", err)
		require.Equal(t, "reading task failed", status.Convert(err).Message())
	}

	t.Run("GetTask is a fixed internal error on both services", func(t *testing.T) {
		t.Parallel()

		_, err := ts.tasks.GetTask(member, tasksv1.GetTaskRequest_builder{Id: new(bad.GetId())}.Build())
		requireReadFailed(t, err)

		_, err = ts.admin.GetTask(ts.globalAdmin, taskadmin.GetTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(bad.GetId()),
		}.Build())
		requireReadFailed(t, err)
	})

	t.Run("ListTasks fails every page holding it on both services", func(t *testing.T) {
		t.Parallel()

		_, err := ts.tasks.ListTasks(member, tasksv1.ListTasksRequest_builder{}.Build())
		requireReadFailed(t, err)

		_, err = ts.admin.ListTasks(ts.globalAdmin, taskadmin.ListTasksRequest_builder{
			AccountId: new(acmeAccountID),
		}.Build())
		requireReadFailed(t, err)
	})

	t.Run("a page without it is still served", func(t *testing.T) {
		t.Parallel()

		resp, err := ts.tasks.ListTasks(member, tasksv1.ListTasksRequest_builder{PageSize: new(int32(1))}.Build())
		require.NoError(t, err)
		require.Equal(t, []string{newer.GetId()}, taskIDs(resp.GetTasks()))
	})
}

func TestServerListsTaskKinds(t *testing.T) {
	t.Parallel()

	ts := newTasksServer(t, &fakeTaskWorkflows{})

	resp, err := ts.admin.ListTaskKinds(ts.globalAdmin, taskadmin.ListTaskKindsRequest_builder{}.Build())
	require.NoError(t, err)
	require.Len(t, resp.GetKinds(), 1)

	kind := resp.GetKinds()[0]
	require.Equal(t, "noop", kind.GetName())
	require.Equal(t, noopImage, kind.GetImage())
	require.NotEmpty(t, kind.GetDescription())
	require.Len(t, kind.GetPermissions(), 1)
	require.Equal(t, "update", kind.GetPermissions()[0].GetVerb())
	require.Equal(t, "secrets", kind.GetPermissions()[0].GetResource())
}

func TestServerScopesTasksToTheCallersAccount(t *testing.T) {
	t.Parallel()

	ts := newTasksServer(t, &fakeTaskWorkflows{})
	globex := ts.createAccount(t, "Globex")
	ts.createSite(t, acmeAccountID, "edge-1")
	ts.createSite(t, acmeAccountID, "edge-2")
	ts.createSite(t, globex, "edge-1")

	first := ts.createTask(t, acmeAccountID, "edge-1")
	second := ts.createTask(t, acmeAccountID, "edge-2")
	foreign := ts.createTask(t, globex, "edge-1")
	_, err := ts.admin.CancelTask(ts.globalAdmin, taskadmin.CancelTaskRequest_builder{
		AccountId: new(acmeAccountID), Id: new(second.GetId()),
	}.Build())
	require.NoError(t, err)

	member := servertest.TokenContext(t, ts.broker.AccountUser(t))

	tests := []struct {
		name string
		req  *tasksv1.ListTasksRequest
		want []string
	}{
		{name: "every task of the caller's account", req: tasksv1.ListTasksRequest_builder{}.Build(), want: []string{second.GetId(), first.GetId()}},
		{
			name: "filtered by site",
			req:  tasksv1.ListTasksRequest_builder{SiteId: new("edge-1")}.Build(),
			want: []string{first.GetId()},
		},
		{
			name: "filtered by state",
			req:  tasksv1.ListTasksRequest_builder{State: tasksv1.State_STATE_CANCELLED.Enum()}.Build(),
			want: []string{second.GetId()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := ts.tasks.ListTasks(member, tt.req)
			require.NoError(t, err)
			require.Equal(t, tt.want, taskIDs(resp.GetTasks()))
		})
	}

	t.Run("GetTask returns the caller's task", func(t *testing.T) {
		got, err := ts.tasks.GetTask(member, tasksv1.GetTaskRequest_builder{Id: new(first.GetId())}.Build())
		require.NoError(t, err)
		require.Equal(t, first.GetId(), got.GetTask().GetId())
	})

	t.Run("GetTask with another account's task ID is not found", func(t *testing.T) {
		_, err := ts.tasks.GetTask(member, tasksv1.GetTaskRequest_builder{Id: new(foreign.GetId())}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
		require.Equal(t, "task not found", status.Convert(err).Message())
	})

	t.Run("a global admin sees only the platform account's tasks", func(t *testing.T) {
		resp, err := ts.tasks.ListTasks(ts.globalAdmin, tasksv1.ListTasksRequest_builder{}.Build())
		require.NoError(t, err)
		require.Empty(t, resp.GetTasks())
	})

	t.Run("the admin service reads the requested account", func(t *testing.T) {
		resp, err := ts.admin.ListTasks(ts.globalAdmin, taskadmin.ListTasksRequest_builder{AccountId: new(globex)}.Build())
		require.NoError(t, err)
		require.Equal(t, []string{foreign.GetId()}, taskIDs(resp.GetTasks()))

		_, err = ts.admin.GetTask(ts.globalAdmin, taskadmin.GetTaskRequest_builder{
			AccountId: new(acmeAccountID), Id: new(foreign.GetId()),
		}.Build())
		require.Equal(t, codes.NotFound, status.Code(err), "error: %v", err)
	})
}

func TestServerPagesTasks(t *testing.T) {
	t.Parallel()

	ts := newTasksServer(t, &fakeTaskWorkflows{})
	globex := ts.createAccount(t, "Globex")
	ts.createSite(t, acmeAccountID, "edge-1")
	ts.createSite(t, globex, "edge-1")

	var acme []string
	for range 3 {
		acme = append(acme, ts.createTask(t, acmeAccountID, "edge-1").GetId())
	}
	for range 3 {
		ts.createTask(t, globex, "edge-1")
	}
	// Newest first: the reverse of creation order.
	newest, oldest := []string{acme[2], acme[1]}, []string{acme[0]}

	member := servertest.TokenContext(t, ts.broker.AccountUser(t))
	type lister func(ctx context.Context, account string, size int32, token string) ([]*tasksv1.Task, string, error)
	services := []struct {
		name string
		ctx  context.Context
		list lister
	}{
		{
			name: "TasksService",
			ctx:  member,
			// The account always comes from the caller.
			list: func(ctx context.Context, _ string, size int32, token string) ([]*tasksv1.Task, string, error) {
				resp, err := ts.tasks.ListTasks(ctx, tasksv1.ListTasksRequest_builder{
					PageSize: new(size), PageToken: new(token),
				}.Build())
				return resp.GetTasks(), resp.GetNextPageToken(), err
			},
		},
		{
			name: "TaskAdminService",
			ctx:  ts.globalAdmin,
			list: func(ctx context.Context, account string, size int32, token string) ([]*tasksv1.Task, string, error) {
				resp, err := ts.admin.ListTasks(ctx, taskadmin.ListTasksRequest_builder{
					AccountId: new(account), PageSize: new(size), PageToken: new(token),
				}.Build())
				return resp.GetTasks(), resp.GetNextPageToken(), err
			},
		},
	}

	// A token from globex's listing, through the admin service.
	globexPage, err := ts.admin.ListTasks(ts.globalAdmin, taskadmin.ListTasksRequest_builder{
		AccountId: new(globex), PageSize: new(int32(1)),
	}.Build())
	require.NoError(t, err)
	foreignToken := globexPage.GetNextPageToken()
	require.NotEmpty(t, foreignToken)

	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

	for _, svc := range services {
		t.Run(svc.name, func(t *testing.T) {
			t.Run("pages run newest first and the last has no token", func(t *testing.T) {
				page, next, err := svc.list(svc.ctx, acmeAccountID, 2, "")
				require.NoError(t, err)
				require.Equal(t, newest, taskIDs(page))
				require.NotEmpty(t, next)

				page, next, err = svc.list(svc.ctx, acmeAccountID, 2, next)
				require.NoError(t, err)
				require.Equal(t, oldest, taskIDs(page))
				require.Empty(t, next)
			})

			t.Run("a page size of 0 returns every task", func(t *testing.T) {
				page, next, err := svc.list(svc.ctx, acmeAccountID, 0, "")
				require.NoError(t, err)
				require.Equal(t, slices.Concat(newest, oldest), taskIDs(page))
				require.Empty(t, next)
			})

			t.Run("another account's token returns only the listed account's tasks", func(t *testing.T) {
				// globex's tasks are all newer than acmeco's, so the cursor
				// is past every acmeco task: the whole account comes back.
				page, _, err := svc.list(svc.ctx, acmeAccountID, 0, foreignToken)
				require.NoError(t, err)
				require.Equal(t, slices.Concat(newest, oldest), taskIDs(page))
			})

			tokens := map[string]string{
				"a token that isn't base64url":   "!!",
				"a token without a time":         encode("8f2c3b8e-1f3a-4c55-9d2e-0b1a2c3d4e5f"),
				"a token whose time won't parse": encode("yesterday 8f2c3b8e-1f3a-4c55-9d2e-0b1a2c3d4e5f"),
				"a token whose ID isn't a UUID":  encode(time.Now().UTC().Format(time.RFC3339Nano) + " nope"),
			}
			for name, token := range tokens {
				t.Run(name+" is an invalid argument", func(t *testing.T) {
					_, _, err := svc.list(svc.ctx, acmeAccountID, 2, token)
					require.Equal(t, codes.InvalidArgument, status.Code(err), "error: %v", err)
					require.Equal(t, "invalid page token", status.Convert(err).Message())
				})
			}
		})
	}
}

// Nudge records the call, and whether ctx was live, and returns f's
// nudgeErr.
func (f *fakeTaskWorkflows) Nudge(ctx context.Context, accountID, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.nudged = append(f.nudged, taskCall{accountID, taskID})
	f.nudgedLive = append(f.nudgedLive, ctx.Err() == nil)
	return f.nudgeErr
}

// Start records the call and returns f's startErr, or, with blockStart,
// waits for ctx to end and returns its error.
func (f *fakeTaskWorkflows) Start(ctx context.Context, accountID, taskID string) error {
	f.mu.Lock()
	f.started = append(f.started, taskCall{accountID, taskID})
	f.mu.Unlock()

	if f.blockStart {
		<-ctx.Done()
		return ctx.Err()
	}

	return f.startErr
}

// nudgeContextsLive reports, per Nudge call so far, whether its context
// was live.
func (f *fakeTaskWorkflows) nudgeContextsLive() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]bool(nil), f.nudgedLive...)
}

// nudgeCalls returns the Nudge calls so far.
func (f *fakeTaskWorkflows) nudgeCalls() []taskCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]taskCall(nil), f.nudged...)
}

// startCalls returns the Start calls so far.
func (f *fakeTaskWorkflows) startCalls() []taskCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]taskCall(nil), f.started...)
}

// createAccount creates an account directly in the store and returns its ID.
func (ts *tasksServer) createAccount(t *testing.T, name string) string {
	t.Helper()

	acct, err := ts.cfg.Store.CreateAccount(t.Context(), name)
	require.NoError(t, err)
	return acct.ID
}

// createSite creates a site directly in the store.
func (ts *tasksServer) createSite(t *testing.T, accountID, id string) {
	t.Helper()

	_, err := ts.cfg.Store.CreateSite(t.Context(), accountID, id, "")
	require.NoError(t, err)
}

// createTask creates a noop task for the site as a global admin.
func (ts *tasksServer) createTask(t *testing.T, accountID, siteID string) *tasksv1.Task {
	t.Helper()

	resp, err := ts.admin.CreateTask(ts.globalAdmin, taskadmin.CreateTaskRequest_builder{
		AccountId: new(accountID), SiteId: new(siteID), Kind: new("noop"),
	}.Build())
	require.NoError(t, err)
	return resp.GetTask()
}

// report moves the task through the given states as its site would.
func (ts *tasksServer) report(t *testing.T, task *tasksv1.Task, siteID string, states ...store.TaskState) {
	t.Helper()

	for _, state := range states {
		_, err := ts.cfg.Store.ReportTask(t.Context(), task.GetAccountId(), task.GetId(), siteID,
			store.TaskReport{State: state})
		require.NoError(t, err)
	}
}

// setResult writes result as task's stored result with SQL, bypassing the
// store's checks.
func (ts *tasksServer) setResult(t *testing.T, task *tasksv1.Task, result string) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), ts.databaseURL)
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()

	tag, err := conn.Exec(t.Context(), `UPDATE tasks SET result = $1::jsonb WHERE account_id = $2 AND id = $3`,
		result, task.GetAccountId(), task.GetId())
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
}

// platformMember returns a context authenticated as a platform account user
// with no admin role (newTasksServerWith lets the platform connector sign in
// users without a role claim).
func (ts *tasksServer) platformMember(t *testing.T) context.Context {
	t.Helper()

	return servertest.TokenContext(t, ts.broker.Mint(t, servertest.PlatformClientID, servertest.PlatformConnectorID,
		map[string]any{"sub": "member", "groups": []string{"tmprl-platform-staff"}}))
}

// newTasksServer starts a control plane whose task workflows are workflows
// and whose registry runs noop in noopImage.
func newTasksServer(t *testing.T, workflows *fakeTaskWorkflows) *tasksServer {
	t.Helper()

	return newTasksServerWith(t, workflows, testRegistry(t))
}

// newTasksServerWith is newTasksServer with the given registry. The broker's
// platform connector doesn't require a role claim, so platformMember's users
// are signed in as plain members.
func newTasksServerWith(t *testing.T, workflows *fakeTaskWorkflows, registry *tasks.Registry) *tasksServer {
	t.Helper()

	env := servertest.NewEnv(t)
	broker := servertest.NewBroker(t)
	regs, err := broker.Source().BrokerRegistrations(t.Context())
	require.NoError(t, err)
	for i := range regs.Connectors {
		if regs.Connectors[i].ID == servertest.PlatformConnectorID {
			regs.Connectors[i].RequireRoleClaim = false
		}
	}
	broker.Source().Set(regs)

	cfg, databaseURL := configWithDatabase(t, env, broker)
	cfg.TaskWorkflows = workflows
	cfg.Tasks = registry
	addr := startServer(t, cfg)
	conn := servertest.Dial(t, addr, env.ClientTLS(nil))

	return &tasksServer{
		cfg:         cfg,
		databaseURL: databaseURL,
		broker:      broker,
		workflows:   workflows,
		admin:       taskadmin.NewTaskAdminServiceClient(conn),
		tasks:       tasksv1.NewTasksServiceClient(conn),
		globalAdmin: servertest.TokenContext(t, broker.Mint(t, servertest.PlatformClientID, servertest.PlatformConnectorID,
			map[string]any{
				"sub": "op", "email": "op@platform.example.com",
				"groups": []string{"tmprl-platform-admins"},
			})),
	}
}

// taskIDs returns the tasks' IDs, in order.
func taskIDs(ts []*tasksv1.Task) []string {
	ids := make([]string, len(ts))
	for i, task := range ts {
		ids[i] = task.GetId()
	}
	return ids
}

// testRegistry returns the built-in kinds with noop running in noopImage.
func testRegistry(t *testing.T) *tasks.Registry {
	t.Helper()

	r, err := tasks.NewRegistry(map[string]string{"noop": noopImage}, tasks.Builtin())
	require.NoError(t, err)
	return r
}

func TestTaskStatesCoverEveryState(t *testing.T) {
	t.Parallel()

	seen := map[tasksv1.State]taskstate.State{}
	for _, s := range taskstate.All() {
		v, ok := api.TaskStates[s]
		require.True(t, ok, "taskstate %q has no API state", s)
		require.NotEqual(t, tasksv1.State_STATE_UNSPECIFIED, v, "taskstate %q maps to unspecified", s)
		require.Equal(t, "STATE_"+string(s), v.String())

		other, dup := seen[v]
		require.False(t, dup, "taskstate %q and %q map to the same API state %s", s, other, v)
		seen[v] = s
	}
}
