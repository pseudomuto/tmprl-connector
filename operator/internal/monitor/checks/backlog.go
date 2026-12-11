package checks

import (
	"context"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

const backingUpAge, badlyBackedUpAge = 60.0, 300.0 // seconds

type backlog struct{}

func (backlog) Name() string { return "backlog" }

func (backlog) Run(ctx context.Context, t Target) Result {
	if r, skip := t.preflight(ctx); skip {
		return r
	}

	age, ok, err := t.scalar(ctx, "max("+t.metric("approximate_backlog_age_seconds")+")")
	switch {
	case err != nil:
		return Result{State: sitehealth.Unknown, Reason: reasonQueryFailed}
	case !ok:
		return Result{State: sitehealth.Healthy, Reason: "no task queue backlog"}
	case age > badlyBackedUpAge:
		return Result{State: sitehealth.Unhealthy, Reason: "task queues are badly backed up"}
	case age > backingUpAge:
		return Result{State: sitehealth.Degraded, Reason: "task queues are backing up"}
	default:
		return Result{State: sitehealth.Healthy, Reason: "task queue backlog is low"}
	}
}
