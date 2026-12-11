package checks

import (
	"context"
	"errors"

	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

type frontend struct{}

func (frontend) Name() string { return "frontend" }

func (frontend) Run(ctx context.Context, t Target) Result {
	if _, err := t.Frontend.GetSystemInfo(ctx, &workflowservice.GetSystemInfoRequest{}); err != nil {
		return notAnswering(err)
	}
	return Result{State: sitehealth.Healthy, Reason: "frontend is answering"}
}

// notAnswering is the result when the frontend can't be reached in time.
func notAnswering(err error) Result {
	return Result{State: sitehealth.Unhealthy, Reason: "frontend isn't answering", Cause: err}
}

// unreachable reports whether err means the frontend couldn't be reached in
// time, rather than that it answered with an error.
func unreachable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch status.Code(err) {
	case codes.DeadlineExceeded, codes.Unavailable:
		return true
	default:
		return false
	}
}
