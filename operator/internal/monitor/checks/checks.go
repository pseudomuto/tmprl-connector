package checks

import (
	"context"
	"fmt"
	"math"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"go.temporal.io/api/workflowservice/v1"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporalconn/adminpb"
)

const (
	reasonNoPrometheus = "prometheus isn't configured"
	reasonQueryFailed  = "prometheus query failed"
	reasonNoMetrics    = "no metrics for this cluster"
)

type (
	// Result is one check's state and its fixed reason.
	Result struct {
		State  sitehealth.State
		Reason string
		// Cause is the error behind a result, for logs only: it's never
		// reported, since it can carry addresses or raw server text.
		Cause error
	}

	// PromQuerier is the part of the Prometheus API the checks use.
	PromQuerier interface {
		Query(ctx context.Context, query string, ts time.Time, opts ...promv1.Option) (model.Value, promv1.Warnings, error)
	}

	// Target is what the checks run against: one Site's cluster.
	Target struct {
		// Site is the Site's name, for logs.
		Site string

		Frontend workflowservice.WorkflowServiceClient
		Admin    adminpb.AdminServiceClient
		// Prometheus is nil when the Site has none.
		Prometheus PromQuerier
		// Selector narrows the metric series to this cluster, in PromQL
		// matcher form; empty matches every series.
		Selector string
		// Now is when queries are evaluated; nil means time.Now.
		Now func() time.Time

		// preflighted is set by WithPreflight, with skip the result every
		// Prometheus check reports when they can't run (nil when they can).
		preflighted bool
		skip        *Result
	}

	// Check is one site health check.
	Check interface {
		// Name is the check's wire ID.
		Name() string
		// Run checks t. Its reason is fixed; any error goes in Cause, for
		// logs. It must return soon after ctx is done: the monitor stops
		// waiting at its deadline, but a Run that never returns leaks.
		Run(ctx context.Context, t Target) Result
	}
)

// All returns every check, in the order they're reported.
func All() []Check {
	return []Check{frontend{}, membership{}, persistence{}, shards{}, backlog{}}
}

// metric is name restricted to t's selector.
func (t Target) metric(name string) string {
	return fmt.Sprintf("%s{%s}", name, t.Selector)
}

// scalar runs query and returns its first sample's value, whether it had
// one, and whether the query failed.
func (t Target) scalar(ctx context.Context, query string) (v float64, ok bool, err error) {
	now := time.Now
	if t.Now != nil {
		now = t.Now
	}
	val, _, err := t.Prometheus.Query(ctx, query, now())
	if err != nil {
		return 0, false, err
	}
	vec, isVec := val.(model.Vector)
	if !isVec || len(vec) == 0 {
		return 0, false, nil
	}
	return float64(vec[0].Value), true, nil
}

// preflight returns a result when the Prometheus checks can't run: there's
// no Prometheus, it fails, or it has no metrics for this cluster.
func (t Target) preflight(ctx context.Context) (Result, bool) {
	if t.preflighted {
		if t.skip != nil {
			return *t.skip, true
		}
		return Result{}, false
	}
	if t.Prometheus == nil {
		return Result{State: sitehealth.Unknown, Reason: reasonNoPrometheus}, true
	}
	n, ok, err := t.scalar(ctx, "count("+t.metric("build_information")+")")
	switch {
	case err != nil:
		return queryFailed(err), true
	case !ok || n == 0 || math.IsNaN(n):
		return Result{State: sitehealth.Unknown, Reason: reasonNoMetrics}, true
	}
	return Result{}, false
}

// queryFailed is the result of a Prometheus query that errored.
func queryFailed(err error) Result {
	return Result{State: sitehealth.Unknown, Reason: reasonQueryFailed, Cause: err}
}

// WithPreflight returns t with the Prometheus metrics check already run, so
// the Prometheus checks share one query per run instead of each running it.
func WithPreflight(ctx context.Context, t Target) Target {
	r, skip := t.preflight(ctx)
	t.preflighted = true
	if skip {
		t.skip = &r
	}
	return t
}
