package sitedetails

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails/adminpb"
)

// adminNodeCounter counts nodes with the server's AdminService, through the
// minimal mirror in adminpb (see doc.go for why it's a mirror).
type adminNodeCounter struct{ client adminpb.AdminServiceClient }

// NewNodeCounter returns a NodeCounter that calls the server's
// AdminService.DescribeCluster over conn. It reads only each membership
// ring's role and member count: the mirror it decodes with has no fields for
// member addresses, so they stay raw unknown bytes that nothing reads.
func NewNodeCounter(conn grpc.ClientConnInterface) NodeCounter {
	return adminNodeCounter{client: adminpb.NewAdminServiceClient(conn)}
}

// NodeCounts returns the member count of each ring, keyed by the ring's role
// as the server names it. The RPC's error is wrapped with %w, so callers can
// still read its gRPC status.
func (a adminNodeCounter) NodeCounts(ctx context.Context) (map[string]int, error) {
	resp, err := a.client.DescribeCluster(ctx, adminpb.DescribeClusterRequest_builder{}.Build())
	if err != nil {
		return nil, fmt.Errorf("describing the cluster: %w", err)
	}

	counts := map[string]int{}
	for _, ring := range resp.GetMembershipInfo().GetRings() {
		counts[ring.GetRole()] += int(ring.GetMemberCount())
	}
	return counts, nil
}
