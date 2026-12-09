package sitedetails_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

var collectedAt = time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC)

type (
	fakeFrontend struct {
		workflowservice.WorkflowServiceClient
		info *workflowservice.GetClusterInfoResponse
		err  error
	}

	fakeOperator struct {
		operatorservice.OperatorServiceClient
		pages [][]*operatorservice.ClusterMetadata
		err   error

		// nextToken, when set, replaces the pages: it gives the token each
		// response carries, by the call's number (from 1), and calls counts
		// them.
		nextToken func(call int) []byte
		calls     *atomic.Int32
	}

	nodeCounterFunc func(ctx context.Context) (map[string]int, error)
)

func TestCollectCluster(t *testing.T) {
	t.Parallel()

	t.Run("cluster info comes from GetClusterInfo", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Equal(t, 1, r.SchemaVersion)
		require.Equal(t, collectedAt, r.CollectedAt)
		require.Equal(t, "168h", r.Window)
		require.Equal(t, sitedetails.Cluster{
			Name:              "active",
			ID:                "c-1",
			ServerVersion:     "1.29.1",
			HistoryShardCount: 512,
			PersistenceStore:  "postgres12",
			VisibilityStore:   "elasticsearch",
			SupportedClients:  map[string]string{"temporal-go": ">=1.0.0"},
			Clusters: []sitedetails.RemoteCluster{
				{Name: "active", ConnectionEnabled: true, ReplicationEnabled: true},
				{Name: "standby", ConnectionEnabled: false, ReplicationEnabled: true},
			},
		}, r.Cluster)
	})

	t.Run("a GetClusterInfo failure fails Collect", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)
		c.Frontend = fakeFrontend{err: status.Error(codes.Unavailable, "connection refused")}
		_, err := c.Collect(t.Context())
		require.ErrorContains(t, err, "connection refused")
	})

	t.Run("a ListClusters failure is the cluster section's error", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)
		c.Operator = fakeOperator{err: status.Error(codes.Unimplemented, "unknown method")}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, "not supported by this server", r.Cluster.Error)
		require.Equal(t, "active", r.Cluster.Name)
		require.Empty(t, r.Cluster.Clusters)
	})

	t.Run("a repeated page token is the cluster section's error", func(t *testing.T) {
		t.Parallel()

		calls := new(atomic.Int32)
		c := newCollector(t)
		c.Operator = fakeOperator{
			calls:     calls,
			nextToken: func(int) []byte { return []byte("same") },
		}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Contains(t, r.Cluster.Error, "repeated a page token")
		require.Empty(t, r.Cluster.Clusters)
		require.EqualValues(t, 2, calls.Load())
	})

	t.Run("pages past the cap are the cluster section's error", func(t *testing.T) {
		t.Parallel()

		calls := new(atomic.Int32)
		c := newCollector(t)
		c.Operator = fakeOperator{
			calls:     calls,
			nextToken: func(call int) []byte { return []byte{byte(call)} },
		}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Contains(t, r.Cluster.Error, "too many pages")
		require.EqualValues(t, sitedetails.ClustersMaxPages, calls.Load())
	})
}

func TestCollectNodes(t *testing.T) {
	t.Parallel()

	t.Run("node counts are keyed by the server's ring roles", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, sitedetails.Nodes{
			Counts: map[string]int{"frontend": 3, "history": 6, "matching": 3, "worker": 2},
		}, r.Nodes)
	})

	t.Run("a denied admin call reports permission denied and the rest still runs", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)
		c.Admin = nodeCounterFunc(func(context.Context) (map[string]int, error) {
			return nil, status.Error(codes.PermissionDenied, "caller 10.0.0.7 lacks admin")
		})
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, "permission denied", r.Nodes.Error)
		require.Empty(t, r.Nodes.Counts)
		require.Equal(t, "active", r.Cluster.Name)
		require.Len(t, r.Cluster.Clusters, 2)

		raw, err := json.Marshal(r)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "10.0.0.7")
	})

	t.Run("node counts carry no addresses", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)
		c.Admin = sitedetails.NewNodeCounter(adminServer(t, describeClusterResponse(t)))
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, map[string]int{"frontend": 2, "history": 1}, r.Nodes.Counts)

		raw, err := json.Marshal(r)
		require.NoError(t, err)
		var nodes map[string]any
		require.NoError(t, json.Unmarshal(raw, &struct {
			Nodes *map[string]any `json:"nodes"`
		}{&nodes}))
		require.Equal(t, map[string]any{"frontend": 2.0, "history": 1.0, "error": ""}, nodes)
		require.NotContains(t, string(raw), "members")
		require.NotContains(t, string(raw), ":7233")
		require.NotContains(t, string(raw), "10.0.0.")
	})

	t.Run("each error kind maps to its fixed message", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			err  error
			want string
		}{
			{status.Error(codes.PermissionDenied, "no"), "permission denied"},
			{status.Error(codes.Unimplemented, "no"), "not supported by this server"},
			{status.Error(codes.Internal, "db at 10.0.0.9:5432 down"), "request failed"},
			{io.ErrUnexpectedEOF, "request failed"},
		} {
			c := newCollector(t)
			c.Admin = nodeCounterFunc(func(context.Context) (map[string]int, error) {
				return nil, tc.err
			})
			r, err := c.Collect(t.Context())
			require.NoError(t, err)
			require.Equal(t, tc.want, r.Nodes.Error, "for %v", tc.err)
		}
	})

	t.Run("no admin client reports the nodes as not supported", func(t *testing.T) {
		t.Parallel()

		c := newCollector(t)
		c.Admin = nil
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, "not supported by this server", r.Nodes.Error)
	})
}

func (f fakeFrontend) GetClusterInfo(
	context.Context,
	*workflowservice.GetClusterInfoRequest,
	...grpc.CallOption,
) (*workflowservice.GetClusterInfoResponse, error) {
	return f.info, f.err
}

func (f fakeOperator) ListClusters(
	_ context.Context,
	req *operatorservice.ListClustersRequest,
	_ ...grpc.CallOption,
) (*operatorservice.ListClustersResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.nextToken != nil {
		return &operatorservice.ListClustersResponse{
			NextPageToken: f.nextToken(int(f.calls.Add(1))),
		}, nil
	}
	page := 0
	if tok := req.GetNextPageToken(); len(tok) > 0 {
		page = int(tok[0])
	}
	resp := &operatorservice.ListClustersResponse{Clusters: f.pages[page]}
	if page+1 < len(f.pages) {
		resp.NextPageToken = []byte{byte(page + 1)}
	}
	return resp, nil
}

func (f nodeCounterFunc) NodeCounts(ctx context.Context) (map[string]int, error) { return f(ctx) }

func newCollector(t *testing.T) *sitedetails.Collector {
	t.Helper()

	return &sitedetails.Collector{
		Frontend: fakeFrontend{info: &workflowservice.GetClusterInfoResponse{
			ClusterName:       "active",
			ClusterId:         "c-1",
			ServerVersion:     "1.29.1",
			HistoryShardCount: 512,
			PersistenceStore:  "postgres12",
			VisibilityStore:   "elasticsearch",
			SupportedClients:  map[string]string{"temporal-go": ">=1.0.0"},
		}},
		Operator: fakeOperator{pages: [][]*operatorservice.ClusterMetadata{
			{{
				ClusterName:          "active",
				Address:              "10.0.0.1:7233",
				IsConnectionEnabled:  true,
				IsReplicationEnabled: true,
			}},
			{{
				ClusterName:          "standby",
				Address:              "10.0.0.2:7233",
				IsReplicationEnabled: true,
			}},
		}},
		Admin: nodeCounterFunc(func(context.Context) (map[string]int, error) {
			return map[string]int{"frontend": 3, "history": 6, "matching": 3, "worker": 2}, nil
		}),
		Window: 168 * time.Hour,
		Now:    func() time.Time { return collectedAt },
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func (f fakeFrontend) ListNamespaces(
	context.Context,
	*workflowservice.ListNamespacesRequest,
	...grpc.CallOption,
) (*workflowservice.ListNamespacesResponse, error) {
	return &workflowservice.ListNamespacesResponse{}, nil
}
