package checks

import (
	"context"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

type shards struct{}

func (shards) Name() string { return "shards" }

func (shards) Run(ctx context.Context, t Target) Result {
	if r, skip := t.preflight(ctx); skip {
		return r
	}

	total, ok, err := t.scalar(ctx, "sum("+t.metric("numshards_gauge")+")")
	if err != nil {
		return queryFailed(err)
	}
	if !ok || total <= 0 {
		return Result{State: sitehealth.Unknown, Reason: "no shard metrics"}
	}

	// A host that gives up a shard counts it removed; a host that takes one
	// over, including from a host that crashed (which counts nothing), counts
	// it created. increase() only sees growth within one process, so a
	// restarted host's startup acquisitions don't count (see the package
	// doc). Neither counter exists until it first moves, so no series means
	// none did.
	removed, _, err := t.scalar(ctx, "sum(increase("+t.metric("sharditem_removed_count")+"[5m])) or vector(0)")
	if err != nil {
		return queryFailed(err)
	}
	acquired, _, err := t.scalar(ctx, "sum(increase("+t.metric("sharditem_created_count")+"[5m])) or vector(0)")
	if err != nil {
		return queryFailed(err)
	}
	moved := max(removed, acquired)

	switch {
	case moved >= total:
		return Result{State: sitehealth.Unhealthy, Reason: "every shard moved recently"}
	case moved >= 1:
		return Result{State: sitehealth.Degraded, Reason: "shards are moving between hosts"}
	default:
		return Result{State: sitehealth.Healthy, Reason: "shard ownership is stable"}
	}
}
