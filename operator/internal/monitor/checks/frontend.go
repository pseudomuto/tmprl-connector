package checks

import (
	"context"

	"go.temporal.io/api/workflowservice/v1"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

type frontend struct{}

func (frontend) Name() string { return "frontend" }

func (frontend) Run(ctx context.Context, t Target) Result {
	if _, err := t.Frontend.GetSystemInfo(ctx, &workflowservice.GetSystemInfoRequest{}); err != nil {
		return Result{State: sitehealth.Unhealthy, Reason: "frontend isn't answering"}
	}
	return Result{State: sitehealth.Healthy, Reason: "frontend is answering"}
}
