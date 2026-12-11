package checks

import (
	"context"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporalconn/adminpb"
)

// maxMembershipChanges is how many history membership changes one host may
// see in 5m and still be HEALTHY. Only history hosts emit the counter, once
// per host per change, so it's taken per host, not summed, which would grow
// with the cluster.
const maxMembershipChanges = 10

type membership struct{}

func (membership) Name() string { return "membership" }

func (membership) Run(ctx context.Context, t Target) Result {
	resp, err := t.Admin.DescribeCluster(ctx, adminpb.DescribeClusterRequest_builder{}.Build())
	if err != nil {
		if unreachable(err) {
			return notAnswering(err)
		}
		return Result{State: sitehealth.Unknown, Reason: "cluster membership isn't available", Cause: err}
	}

	members := map[string]int32{}
	for _, ring := range resp.GetMembershipInfo().GetRings() {
		members[ring.GetRole()] += ring.GetMemberCount()
	}
	for _, role := range []string{"frontend", "history", "matching"} {
		if members[role] <= 0 {
			return Result{State: sitehealth.Unhealthy, Reason: "no " + role + " members"}
		}
	}

	// The flapping part is extra: without Prometheus, or when it fails, the
	// ring counts have already answered.
	if _, skip := t.preflight(ctx); !skip {
		q := "max(increase(" + t.metric("membership_changed_count") + "[5m]))"
		if n, ok, err := t.scalar(ctx, q); err == nil && ok && n > maxMembershipChanges {
			return Result{State: sitehealth.Degraded, Reason: "history membership is changing often"}
		}
	}
	return Result{State: sitehealth.Healthy, Reason: "every service has members"}
}
