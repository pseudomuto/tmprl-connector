package api_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/taskreports/v1"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

// testTaskID is a task ID that passes the request's UUID rule.
const testTaskID = "0b8e7c9e-3f0a-4d38-9d43-6f1c2f8c1a11"

// fakeReports records the reports it receives and returns err.
type fakeReports struct {
	mu       sync.Mutex
	err      error
	account  string
	taskID   string
	report   taskwf.Report
	deadline time.Time
	hasDL    bool
	calls    int
	// block makes Report wait for its context, like a hung Temporal call.
	block bool
}

func (f *fakeReports) Report(ctx context.Context, accountID, taskID string, r taskwf.Report) error {
	f.mu.Lock()
	f.calls++
	f.account, f.taskID, f.report = accountID, taskID, r
	f.deadline, f.hasDL = ctx.Deadline()
	block, err := f.block, f.err
	f.mu.Unlock()

	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func TestReportGoesToTheTaskWorkflow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *taskreports.ReportRequest
		want taskwf.Report
	}{
		{
			name: "an accepted report",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_ACCEPTED.Enum(),
			}.Build(),
			want: taskwf.Report{SiteID: "gcp-1", State: "ACCEPTED"},
		},
		{
			name: "a running report with a reason",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_RUNNING.Enum(),
				Reason: new("the Job's pod started"),
			}.Build(),
			want: taskwf.Report{SiteID: "gcp-1", State: "RUNNING", Reason: "the Job's pod started"},
		},
		{
			name: "a succeeded report passes its result through unchanged",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_SUCCEEDED.Enum(),
				Result: []byte(`{"count": 1.50, "ok": true}`),
			}.Build(),
			want: taskwf.Report{
				SiteID: "gcp-1",
				State:  "SUCCEEDED",
				Result: []byte(`{"count": 1.50, "ok": true}`),
			},
		},
		{
			name: "a failed report with an empty result has no result",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_FAILED.Enum(),
				Reason: new("image pull failed"),
				Result: []byte{},
			}.Build(),
			want: taskwf.Report{SiteID: "gcp-1", State: "FAILED", Reason: "image pull failed"},
		},
		{
			// The workflow ID takes the canonical lowercase form, which
			// protovalidate's UUID rule doesn't require.
			name: "an uppercase task ID reaches the workflow in lowercase",
			req: taskreports.ReportRequest_builder{
				TaskId: new(strings.ToUpper(testTaskID)),
				State:  taskreports.ReportState_REPORT_STATE_RUNNING.Enum(),
			}.Build(),
			want: taskwf.Report{SiteID: "gcp-1", State: "RUNNING"},
		},
		{
			name: "a cancelled report",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_CANCELLED.Enum(),
			}.Build(),
			want: taskwf.Report{SiteID: "gcp-1", State: "CANCELLED"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			fake := &fakeReports{}
			cfg := config(t, env)
			cfg.Reports = fake
			addr := startServer(t, cfg)
			site := env.Issuing.IssueSite(t, "acmeco", "gcp-1")

			conn := servertest.Dial(t, addr, env.ClientTLS(&site))
			_, err := taskreports.NewTaskReportsServiceClient(conn).Report(t.Context(), tt.req)
			require.NoError(t, err)

			fake.mu.Lock()
			defer fake.mu.Unlock()
			require.Equal(t, 1, fake.calls)
			require.Equal(t, "acmeco", fake.account)
			require.Equal(t, testTaskID, fake.taskID)
			require.Equal(t, tt.want, fake.report)
			if len(tt.want.Result) == 0 {
				require.Nil(t, fake.report.Result, "an absent result must be nil, not empty bytes or null")
			}
			require.True(t, fake.hasDL, "the report context has no deadline")
			require.Positive(t, time.Until(fake.deadline))
			require.LessOrEqual(t, time.Until(fake.deadline), 5*time.Second)
		})
	}
}

// reportClient starts a data plane with fake as its report sink and returns a
// client authenticated as a site.
func reportClient(t *testing.T, fake *fakeReports) taskreports.TaskReportsServiceClient {
	t.Helper()

	env := servertest.NewEnv(t)
	cfg := config(t, env)
	cfg.Reports = fake
	addr := startServer(t, cfg)
	site := env.Issuing.IssueSite(t, "acmeco", "gcp-1")

	return taskreports.NewTaskReportsServiceClient(servertest.Dial(t, addr, env.ClientTLS(&site)))
}

func TestReportSendsEveryReportState(t *testing.T) {
	t.Parallel()

	fake := &fakeReports{}
	client := reportClient(t, fake)

	got := map[taskstate.State]bool{}
	for value, name := range taskreports.ReportState_name {
		if name == "REPORT_STATE_UNSPECIFIED" {
			continue
		}

		_, err := client.Report(t.Context(), taskreports.ReportRequest_builder{
			TaskId: new(testTaskID),
			State:  taskreports.ReportState(value).Enum(),
		}.Build())
		require.NoError(t, err, name)

		fake.mu.Lock()
		state := fake.report.State
		fake.mu.Unlock()

		_, verr := taskstate.Report{State: state}.Validate()
		require.NoError(t, verr, "%s maps to %q, which taskstate refuses to report", name, state)
		got[state] = true
	}

	want := map[taskstate.State]bool{}
	for _, s := range taskstate.All() {
		if _, err := (taskstate.Report{State: s}).Validate(); err == nil {
			want[s] = true
		}
	}
	require.Equal(t, want, got)
}

func TestReportRefusesWhatTaskstateRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  *taskreports.ReportRequest
	}{
		{
			name: "a reason one character over the limit",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_FAILED.Enum(),
				Reason: new(strings.Repeat("a", taskstate.MaxReasonChars+1)),
			}.Build(),
		},
		{
			name: "a result with an accepted report",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_ACCEPTED.Enum(),
				Result: []byte(`{"a":1}`),
			}.Build(),
		},
		{
			name: "a result with a running report",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_RUNNING.Enum(),
				Result: []byte(`{"a":1}`),
			}.Build(),
		},
		{
			name: "a result with a cancelled report",
			req: taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_CANCELLED.Enum(),
				Result: []byte(`{"a":1}`),
			}.Build(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fake := &fakeReports{}
			_, err := reportClient(t, fake).Report(t.Context(), tt.req)

			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			fake.mu.Lock()
			defer fake.mu.Unlock()
			require.Zero(t, fake.calls)
		})
	}

	t.Run("a reason of exactly the limit with a result is accepted", func(t *testing.T) {
		t.Parallel()

		fake := &fakeReports{}
		_, err := reportClient(t, fake).Report(t.Context(), taskreports.ReportRequest_builder{
			TaskId: new(testTaskID),
			State:  taskreports.ReportState_REPORT_STATE_SUCCEEDED.Enum(),
			Reason: new(strings.Repeat("é", taskstate.MaxReasonChars)),
			Result: []byte(`{"a":1}`),
		}.Build())
		require.NoError(t, err)

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Equal(t, 1, fake.calls)
	})
}

func TestReportMapsWorkflowErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		err         error
		wantCode    codes.Code
		wantMessage string
	}{
		{
			name:        "an unknown or another site's task is not found",
			err:         taskwf.ErrUnknownTask,
			wantCode:    codes.NotFound,
			wantMessage: "task not found",
		},
		{
			name:        "an illegal transition is a failed precondition",
			err:         taskwf.ErrInvalidTransition,
			wantCode:    codes.FailedPrecondition,
			wantMessage: "task can't move to that state",
		},
		{
			name:        "a malformed report is an invalid argument",
			err:         taskwf.ErrInvalidReport,
			wantCode:    codes.InvalidArgument,
			wantMessage: "invalid task report: check its reason and result",
		},
		{
			name:        "any other error is unavailable without its cause",
			err:         errors.New("dial tcp 10.0.0.5:7233: refused"),
			wantCode:    codes.Unavailable,
			wantMessage: "couldn't record the report, try again later",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			cfg := config(t, env)
			cfg.Reports = &fakeReports{err: tt.err}
			addr := startServer(t, cfg)

			conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
			_, err := taskreports.NewTaskReportsServiceClient(conn).Report(t.Context(), taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_SUCCEEDED.Enum(),
				Result: []byte(`[]`),
			}.Build())

			st, ok := status.FromError(err)
			require.True(t, ok, "expected a gRPC status error, got: %v", err)
			require.Equal(t, tt.wantCode, st.Code())
			require.Equal(t, tt.wantMessage, st.Message())
			require.NotContains(t, st.Message(), "10.0.0.5")
		})
	}
}

func TestReportAnswersBeforeTheCallersDeadline(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		callerLimit time.Duration
		wantWithin  time.Duration
		wantCalled  bool
	}{
		{
			name:        "a hung Temporal call fails before the operator's 10s deadline",
			callerLimit: 10 * time.Second,
			wantWithin:  7 * time.Second,
			wantCalled:  true,
		},
		{
			name:        "a caller with less time than the margin fails fast",
			callerLimit: time.Second,
			wantWithin:  500 * time.Millisecond,
			wantCalled:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			fake := &fakeReports{block: true}
			cfg := config(t, env)
			cfg.Reports = fake
			addr := startServer(t, cfg)

			conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
			ctx, cancel := context.WithTimeout(t.Context(), tt.callerLimit)
			defer cancel()

			start := time.Now()
			_, err := taskreports.NewTaskReportsServiceClient(conn).Report(ctx, taskreports.ReportRequest_builder{
				TaskId: new(testTaskID),
				State:  taskreports.ReportState_REPORT_STATE_ACCEPTED.Enum(),
			}.Build())
			elapsed := time.Since(start)

			st, ok := status.FromError(err)
			require.True(t, ok, "expected a gRPC status error, got: %v", err)
			require.Equal(t, codes.Unavailable, st.Code(), "got: %v", err)
			require.Equal(t, "couldn't record the report, try again later", st.Message())
			require.Less(t, elapsed, tt.wantWithin)

			fake.mu.Lock()
			defer fake.mu.Unlock()
			require.Equal(t, tt.wantCalled, fake.calls > 0)
		})
	}
}
