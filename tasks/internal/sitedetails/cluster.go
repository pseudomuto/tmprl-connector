package sitedetails

import (
	"context"
	"fmt"

	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// clustersPageSize is how many clusters each ListClusters call asks for.
const clustersPageSize = 100

// cluster fills the cluster section. Its error is GetClusterInfo's, which
// fails the report; a ListClusters failure only sets the section's Error.
func (c *Collector) cluster(ctx context.Context) (Cluster, error) {
	info, err := c.Frontend.GetClusterInfo(ctx, &workflowservice.GetClusterInfoRequest{})
	if err != nil {
		return Cluster{}, fmt.Errorf("getting the cluster's info: %w", err)
	}

	cl := Cluster{
		Name:              info.GetClusterName(),
		ID:                info.GetClusterId(),
		ServerVersion:     info.GetServerVersion(),
		HistoryShardCount: info.GetHistoryShardCount(),
		PersistenceStore:  info.GetPersistenceStore(),
		VisibilityStore:   info.GetVisibilityStore(),
		SupportedClients:  info.GetSupportedClients(),
	}

	clusters, err := c.clusters(ctx)
	if err != nil {
		c.Log.WarnContext(ctx, "listing the clusters", "error", err)
		cl.Error = sectionError(err)
		return cl, nil
	}
	cl.Clusters = clusters
	return cl, nil
}

// clusters lists every cluster the server knows of, following pages.
func (c *Collector) clusters(ctx context.Context) ([]RemoteCluster, error) {
	var (
		out   []RemoteCluster
		token []byte
	)
	for {
		resp, err := c.Operator.ListClusters(ctx, &operatorservice.ListClustersRequest{
			PageSize:      clustersPageSize,
			NextPageToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, m := range resp.GetClusters() {
			out = append(out, RemoteCluster{
				Name:               m.GetClusterName(),
				ConnectionEnabled:  m.GetIsConnectionEnabled(),
				ReplicationEnabled: m.GetIsReplicationEnabled(),
			})
		}
		token = resp.GetNextPageToken()
		if len(token) == 0 {
			return out, nil
		}
	}
}

// nodes fills the nodes section from the admin API. A server that denies it
// (a custom authorizer, say) is expected: the section says so and the rest
// of the report still goes out.
func (c *Collector) nodes(ctx context.Context) Nodes {
	if c.Admin == nil {
		return Nodes{Error: sectionError(status.Error(codes.Unimplemented, "no admin client"))}
	}

	counts, err := c.Admin.NodeCounts(ctx)
	if err != nil {
		c.Log.WarnContext(ctx, "counting the cluster's nodes", "error", err)
		return Nodes{Error: sectionError(err)}
	}
	return Nodes{Counts: counts}
}
