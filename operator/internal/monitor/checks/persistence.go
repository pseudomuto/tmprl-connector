package checks

import (
	"context"
	"math"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

const (
	slowP99, verySlowP99           = 1.0, 5.0   // seconds
	elevatedErrors, highErrorRatio = 0.01, 0.10 // of requests
)

type persistence struct{}

func (persistence) Name() string { return "persistence" }

func (persistence) Run(ctx context.Context, t Target) Result {
	if r, skip := t.preflight(ctx); skip {
		return r
	}

	p99, ok, err := t.scalar(ctx,
		"histogram_quantile(0.99, sum by (le) (rate("+t.metric("persistence_latency_bucket")+"[2m])))")
	if err != nil {
		return Result{State: sitehealth.Unknown, Reason: reasonQueryFailed}
	}
	if !ok || math.IsNaN(p99) {
		return Result{State: sitehealth.Unknown, Reason: "no persistence traffic"}
	}

	errRatio, _, err := t.scalar(ctx, "(sum(rate("+t.metric("persistence_errors")+"[2m])) or vector(0)) / sum(rate("+
		t.metric("persistence_requests")+"[2m]))")
	if err != nil {
		return Result{State: sitehealth.Unknown, Reason: reasonQueryFailed}
	}
	if math.IsNaN(errRatio) {
		errRatio = 0
	}

	latency := Result{State: sitehealth.Healthy}
	switch {
	case p99 > verySlowP99:
		latency = Result{State: sitehealth.Unhealthy, Reason: "persistence is very slow"}
	case p99 > slowP99:
		latency = Result{State: sitehealth.Degraded, Reason: "persistence is slow"}
	}
	errs := Result{State: sitehealth.Healthy}
	switch {
	case errRatio > highErrorRatio:
		errs = Result{State: sitehealth.Unhealthy, Reason: "persistence errors are high"}
	case errRatio > elevatedErrors:
		errs = Result{State: sitehealth.Degraded, Reason: "persistence errors are elevated"}
	}

	// The worse dimension decides; on a tie, latency's reason.
	switch {
	case severity(errs.State) > severity(latency.State):
		return errs
	case latency.State == sitehealth.Healthy:
		return Result{State: sitehealth.Healthy, Reason: "persistence is healthy"}
	default:
		return latency
	}
}

// severity orders the states a dimension can be in, best first.
func severity(s sitehealth.State) int {
	switch s {
	case sitehealth.Unhealthy:
		return 2
	case sitehealth.Degraded:
		return 1
	default:
		return 0
	}
}
