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
		return Result{State: sitehealth.Unknown, Reason: reasonQueryFailed}
	}
	if !ok || total <= 0 {
		return Result{State: sitehealth.Unknown, Reason: "no shard metrics"}
	}

	// The removed counter doesn't exist until a shard is lost, so no series
	// means none were.
	removed, _, err := t.scalar(ctx, "sum(increase("+t.metric("sharditem_removed_count")+"[5m])) or vector(0)")
	if err != nil {
		return Result{State: sitehealth.Unknown, Reason: reasonQueryFailed}
	}

	switch {
	case removed >= total:
		return Result{State: sitehealth.Unhealthy, Reason: "most shards moved recently"}
	case removed >= 1:
		return Result{State: sitehealth.Degraded, Reason: "shards are moving between hosts"}
	default:
		return Result{State: sitehealth.Healthy, Reason: "shard ownership is stable"}
	}
}
