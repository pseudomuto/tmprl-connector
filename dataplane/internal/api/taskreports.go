package api

import (
	"context"
	"errors"
	"strings"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/taskreports/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/taskstate"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

// msgReportUnavailable is what callers see when the report can't be
// recorded. It is fixed so Temporal's errors never reach them.
const msgReportUnavailable = "couldn't record the report, try again later"

// reportStates maps each state a site may report to the task state the
// task workflow records.
var reportStates = map[taskreports.ReportState]taskstate.State{
	taskreports.ReportState_REPORT_STATE_ACCEPTED:  taskstate.Accepted,
	taskreports.ReportState_REPORT_STATE_RUNNING:   taskstate.Running,
	taskreports.ReportState_REPORT_STATE_SUCCEEDED: taskstate.Succeeded,
	taskreports.ReportState_REPORT_STATE_FAILED:    taskstate.Failed,
	taskreports.ReportState_REPORT_STATE_CANCELLED: taskstate.Cancelled,
}

// TaskReportsService implements the taskreports.v1.TaskReportsService gRPC
// API: sites report on the tasks delivered to them.
//
// A report is sent to the task's workflow on the control plane's worker,
// which checks the reporting site owns the task and the transition is legal.
// The account and the reporting site come only from the caller's tenant,
// never the request.
//
// Requests are validated by the Server's protovalidate interceptor before they
// reach these methods, and the policy has already required a site.
type TaskReportsService struct {
	taskreports.UnimplementedTaskReportsServiceServer

	reports reporter
	logger  logr.Logger
}

// Report sends the calling site's report on one of its tasks to the task's
// workflow. It returns NotFound for a task that doesn't exist or belongs to
// another site, FailedPrecondition for a state the task can't move to,
// InvalidArgument for a malformed report, and Unavailable when the workflow
// can't be reached, including when the caller's deadline leaves less than
// deadlineMargin to try. Messages are fixed: the cause is only logged, so
// Temporal's address and errors never reach the caller.
func (s *TaskReportsService) Report(ctx context.Context, r *taskreports.ReportRequest) (*taskreports.ReportResponse, error) {
	// The policy guarantees a site tenant; fail closed if that ever breaks
	// rather than report as an empty account or site.
	t, ok := identity.TenantFromContext(ctx)
	if !ok || t.AccountID == "" || t.Principal.Name == "" {
		s.logger.Error(nil, "task report without a site tenant")
		return nil, status.Error(codes.Internal, "internal error")
	}
	// protovalidate's UUID rule accepts uppercase, but a task workflow ID
	// holds the canonical lowercase form, so anything else would never
	// reach the task's workflow.
	site, taskID := t.Principal.Name, strings.ToLower(r.GetTaskId())

	state, ok := reportStates[r.GetState()]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "unknown report state")
	}

	// An empty result is no result: it's left out of the workflow's payload
	// and stored as nil.
	var result []byte
	if len(r.GetResult()) > 0 {
		result = r.GetResult()
	}

	s.logger.Info("task report",
		"account", t.AccountID,
		"site", site,
		"task", taskID,
		"state", state,
	)

	ctx, cancel, ok := temporalContext(ctx)
	if !ok {
		s.logger.Info("not enough time left on the caller's deadline to send the report",
			"account", t.AccountID, "site", site, "task", taskID)
		return nil, status.Error(codes.Unavailable, msgReportUnavailable)
	}
	defer cancel()

	err := s.reports.Report(ctx, t.AccountID, taskID, taskwf.Report{
		SiteID: site,
		State:  state,
		Reason: r.GetReason(),
		Result: result,
	})
	switch {
	case err == nil:
		return &taskreports.ReportResponse{}, nil
	case errors.Is(err, taskwf.ErrUnknownTask):
		s.logger.Info("report on an unknown task or another site's task",
			"account", t.AccountID, "site", site, "task", taskID)
		return nil, status.Error(codes.NotFound, "task not found")
	case errors.Is(err, taskwf.ErrInvalidTransition):
		s.logger.Info("report with an illegal transition",
			"account", t.AccountID, "site", site, "task", taskID, "state", state)
		return nil, status.Error(codes.FailedPrecondition, "task can't move to that state")
	case errors.Is(err, taskwf.ErrInvalidReport):
		s.logger.Info("malformed task report",
			"account", t.AccountID, "site", site, "task", taskID, "error", err.Error())
		return nil, status.Error(codes.InvalidArgument,
			"invalid task report: check its reason and result")
	default:
		s.logger.Error(err, "sending report to the task workflow",
			"account", t.AccountID, "site", site, "task", taskID)
		return nil, status.Error(codes.Unavailable, msgReportUnavailable)
	}
}
