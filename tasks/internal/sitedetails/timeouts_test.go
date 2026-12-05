package sitedetails_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

type (
	// callRecorder records how long each call had before its deadline,
	// zero when it had none, and when block is set, waits for the deadline
	// and fails as a timed-out RPC would.
	callRecorder struct {
		block map[string]bool

		mu       sync.Mutex
		timeouts map[string][]time.Duration
	}

	timeoutFrontend struct {
		workflowservice.WorkflowServiceClient
		rec *callRecorder
	}

	timeoutOperator struct {
		operatorservice.OperatorServiceClient
		rec *callRecorder
	}
)

func TestCollectTimeouts(t *testing.T) {
	t.Parallel()

	collector := func(t *testing.T, rec *callRecorder) *sitedetails.Collector {
		t.Helper()

		c := newCollector(t)
		c.Frontend = timeoutFrontend{rec: rec}
		c.Operator = timeoutOperator{rec: rec}
		c.Admin = nodeCounterFunc(func(ctx context.Context) (map[string]int, error) {
			if err := rec.call(ctx, "NodeCounts"); err != nil {
				return nil, err
			}
			return map[string]int{"frontend": 1}, nil
		})
		return c
	}

	t.Run("every API call has its own 30s timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			rec := &callRecorder{}
			_, err := collector(t, rec).Collect(t.Context())
			require.NoError(t, err)

			require.Equal(t, map[string][]time.Duration{
				"GetClusterInfo":          {30 * time.Second},
				"ListClusters":            {30 * time.Second},
				"NodeCounts":              {30 * time.Second},
				"ListNamespaces":          {30 * time.Second},
				"ListSearchAttributes":    {30 * time.Second},
				"CountWorkflowExecutions": {30 * time.Second, 30 * time.Second},
				"ListWorkflowExecutions":  {30 * time.Second},
			}, rec.timeouts)
		})
	})

	t.Run("namespace calls that time out still give a report", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			rec := &callRecorder{block: map[string]bool{
				"ListSearchAttributes":    true,
				"CountWorkflowExecutions": true,
			}}
			r, err := collector(t, rec).Collect(t.Context())
			require.NoError(t, err)

			require.Len(t, r.Namespaces, 1)
			n := r.Namespaces[0]
			require.Equal(t, "request failed", n.Error)
			require.Nil(t, n.OpenWorkflows)
			require.Nil(t, n.StartedInWindow)
			require.Equal(t, "active", r.Cluster.Name)
		})
	})

	t.Run("a GetClusterInfo that times out fails Collect", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			rec := &callRecorder{block: map[string]bool{"GetClusterInfo": true}}
			_, err := collector(t, rec).Collect(t.Context())
			require.ErrorContains(t, err, "DeadlineExceeded")
		})
	})
}

func (r *callRecorder) call(ctx context.Context, name string) error {
	var timeout time.Duration
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}
	r.mu.Lock()
	if r.timeouts == nil {
		r.timeouts = map[string][]time.Duration{}
	}
	r.timeouts[name] = append(r.timeouts[name], timeout)
	r.mu.Unlock()

	if !r.block[name] {
		return nil
	}
	<-ctx.Done()
	return status.FromContextError(ctx.Err()).Err()
}

func (f timeoutFrontend) GetClusterInfo(
	ctx context.Context,
	_ *workflowservice.GetClusterInfoRequest,
	_ ...grpc.CallOption,
) (*workflowservice.GetClusterInfoResponse, error) {
	if err := f.rec.call(ctx, "GetClusterInfo"); err != nil {
		return nil, err
	}
	return &workflowservice.GetClusterInfoResponse{ClusterName: "active"}, nil
}

func (f timeoutFrontend) ListNamespaces(
	ctx context.Context,
	_ *workflowservice.ListNamespacesRequest,
	_ ...grpc.CallOption,
) (*workflowservice.ListNamespacesResponse, error) {
	if err := f.rec.call(ctx, "ListNamespaces"); err != nil {
		return nil, err
	}
	return &workflowservice.ListNamespacesResponse{
		Namespaces: []*workflowservice.DescribeNamespaceResponse{describeNS("orders", 720*time.Hour)},
	}, nil
}

func (f timeoutFrontend) CountWorkflowExecutions(
	ctx context.Context,
	_ *workflowservice.CountWorkflowExecutionsRequest,
	_ ...grpc.CallOption,
) (*workflowservice.CountWorkflowExecutionsResponse, error) {
	if err := f.rec.call(ctx, "CountWorkflowExecutions"); err != nil {
		return nil, err
	}
	return &workflowservice.CountWorkflowExecutionsResponse{Count: 1}, nil
}

func (f timeoutFrontend) ListWorkflowExecutions(
	ctx context.Context,
	_ *workflowservice.ListWorkflowExecutionsRequest,
	_ ...grpc.CallOption,
) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	if err := f.rec.call(ctx, "ListWorkflowExecutions"); err != nil {
		return nil, err
	}
	return &workflowservice.ListWorkflowExecutionsResponse{}, nil
}

func (o timeoutOperator) ListClusters(
	ctx context.Context,
	_ *operatorservice.ListClustersRequest,
	_ ...grpc.CallOption,
) (*operatorservice.ListClustersResponse, error) {
	if err := o.rec.call(ctx, "ListClusters"); err != nil {
		return nil, err
	}
	return &operatorservice.ListClustersResponse{}, nil
}

func (o timeoutOperator) ListSearchAttributes(
	ctx context.Context,
	_ *operatorservice.ListSearchAttributesRequest,
	_ ...grpc.CallOption,
) (*operatorservice.ListSearchAttributesResponse, error) {
	if err := o.rec.call(ctx, "ListSearchAttributes"); err != nil {
		return nil, err
	}
	return &operatorservice.ListSearchAttributesResponse{}, nil
}
