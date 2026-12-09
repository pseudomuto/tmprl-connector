package sitedetails_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/namespace/v1"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

type (
	nsFrontend struct {
		fakeFrontend
		pages   [][]*workflowservice.DescribeNamespaceResponse
		listErr error

		// nextToken, when set, replaces the pages: it gives the token each
		// response carries, by the call's number (from 1), and listCalls
		// counts them.
		nextToken func(call int) []byte
		listCalls int

		mu        sync.Mutex
		queries   []string
		countErr  error
		sampleErr error
		counts    func(namespace, query string) int64
		sample    []*workflow.WorkflowExecutionInfo
		block     func()
	}

	nsOperator struct {
		fakeOperator
		attrs map[string]int
		err   error
	}
)

func TestCollectNamespaces(t *testing.T) {
	t.Parallel()

	t.Run("temporal-system is left out", func(t *testing.T) {
		t.Parallel()

		c := nsCollector(t, &nsFrontend{pages: [][]*workflowservice.DescribeNamespaceResponse{
			{describeNS("temporal-system", 24*time.Hour), describeNS("orders", 72*time.Hour)},
		}}, nil)
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Len(t, r.Namespaces, 1)
		require.Equal(t, "orders", r.Namespaces[0].Name)
	})

	t.Run("namespaces are paged", func(t *testing.T) {
		t.Parallel()

		c := nsCollector(t, &nsFrontend{pages: [][]*workflowservice.DescribeNamespaceResponse{
			{describeNS("a", time.Hour)},
			{describeNS("b", time.Hour)},
		}}, nil)
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		names := []string{}
		for _, n := range r.Namespaces {
			names = append(names, n.Name)
		}
		require.ElementsMatch(t, []string{"a", "b"}, names)
	})

	t.Run("a namespace's settings are reported", func(t *testing.T) {
		t.Parallel()

		ns := describeNS("orders", 90*time.Second)
		ns.GetConfig().HistoryArchivalState = enumspb.ARCHIVAL_STATE_ENABLED
		ns.IsGlobalNamespace = true
		c := nsCollector(t, &nsFrontend{
			pages: [][]*workflowservice.DescribeNamespaceResponse{{ns, describeNS("other", 72*time.Hour)}},
		}, &nsOperator{attrs: map[string]int{"orders": 3}})
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		byName := map[string]sitedetails.Namespace{}
		for _, n := range r.Namespaces {
			byName[n.Name] = n
		}
		o := byName["orders"]
		require.Equal(t, "registered", o.State)
		require.Equal(t, "90s", o.Retention)
		require.True(t, o.Archival)
		require.True(t, o.Global)
		require.Equal(t, 3, o.CustomSearchAttributes)
		require.Equal(t, "72h", byName["other"].Retention)
		require.False(t, byName["other"].Archival)
	})

	t.Run("counts use the window", func(t *testing.T) {
		t.Parallel()

		// A retention longer than the window keeps every workflow that
		// closed in it, so the window is counted whole.
		fe := &nsFrontend{
			pages: [][]*workflowservice.DescribeNamespaceResponse{{describeNS("orders", 720*time.Hour)}},
			counts: func(_, q string) int64 {
				if q == `ExecutionStatus = "Running"` {
					return 7
				}
				return 42
			},
			sample: []*workflow.WorkflowExecutionInfo{
				{HistoryLength: 10}, {HistoryLength: 20},
			},
		}
		c := nsCollector(t, fe, nil)
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		since := collectedAt.Add(-168 * time.Hour).Format(time.RFC3339)
		require.ElementsMatch(t, []string{
			`ExecutionStatus = "Running"`,
			`StartTime > "` + since + `"`,
			`ExecutionStatus != "Running" AND CloseTime > "` + since + `"`,
		}, fe.queries)

		n := r.Namespaces[0]
		require.Equal(t, int64(7), *n.OpenWorkflows)
		require.Equal(t, int64(42), *n.StartedInWindow)
		require.Equal(t, 15.0, *n.MeanHistoryLength)
		require.InDelta(t, 42.0*15/604800, *n.AvgAps, 1e-12) // the estimate
		require.Empty(t, n.CountedOver)

		raw, err := json.Marshal(n)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "eanHistory")
		require.NotContains(t, string(raw), "countedOver")
	})

	t.Run("a retention shorter than the window narrows the counts", func(t *testing.T) {
		t.Parallel()

		// Closed workflows older than the retention are gone, so counting
		// the whole window would miss them: count the retention instead.
		for _, tc := range []struct {
			retention time.Duration
			span      time.Duration
			counted   string
		}{
			{retention: 24 * time.Hour, span: 24 * time.Hour, counted: "24h"},
			{retention: 90 * time.Minute, span: 90 * time.Minute, counted: "5400s"},
			{retention: 168 * time.Hour, span: 168 * time.Hour},
			{retention: 0, span: 168 * time.Hour}, // unknown: the window
		} {
			fe := &nsFrontend{
				pages:  [][]*workflowservice.DescribeNamespaceResponse{{describeNS("orders", tc.retention)}},
				counts: func(string, string) int64 { return 42 },
				sample: []*workflow.WorkflowExecutionInfo{{HistoryLength: 10}, {HistoryLength: 20}},
			}
			r, err := nsCollector(t, fe, nil).Collect(t.Context())
			require.NoError(t, err)

			since := collectedAt.Add(-tc.span).Format(time.RFC3339)
			require.ElementsMatch(t, []string{
				`ExecutionStatus = "Running"`,
				`StartTime > "` + since + `"`,
				`ExecutionStatus != "Running" AND CloseTime > "` + since + `"`,
			}, fe.queries, tc.retention)

			n := r.Namespaces[0]
			require.InDelta(t, 42.0*15/tc.span.Seconds(), *n.AvgAps, 1e-12, tc.retention)
			require.Equal(t, tc.counted, n.CountedOver, tc.retention)
		}
	})

	t.Run("an empty sample leaves the mean history length unknown", func(t *testing.T) {
		t.Parallel()

		c := nsCollector(t, &nsFrontend{
			pages: [][]*workflowservice.DescribeNamespaceResponse{{describeNS("orders", time.Hour)}},
		}, nil)
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Nil(t, r.Namespaces[0].MeanHistoryLength)
		require.Equal(t, int64(0), *r.Namespaces[0].OpenWorkflows)
	})

	t.Run("a visibility store without counts reports it per namespace", func(t *testing.T) {
		t.Parallel()

		for _, code := range []codes.Code{codes.InvalidArgument, codes.Unimplemented} {
			c := nsCollector(t, &nsFrontend{
				pages:    [][]*workflowservice.DescribeNamespaceResponse{{describeNS("a", time.Hour), describeNS("b", time.Hour)}},
				countErr: status.Error(code, "operation not supported at 10.0.0.4"),
			}, nil)
			r, err := c.Collect(t.Context())
			require.NoError(t, err)
			require.Len(t, r.Namespaces, 2)
			for _, n := range r.Namespaces {
				require.Equal(t, "advanced visibility isn't enabled", n.Error, code.String())
				require.Nil(t, n.OpenWorkflows)
				require.Nil(t, n.StartedInWindow)
				require.Nil(t, n.MeanHistoryLength)
			}
			require.Empty(t, r.NamespacesError)
		}
	})

	t.Run("a failed sample is a request failure, not missing visibility", func(t *testing.T) {
		t.Parallel()

		// The counts worked, so visibility is advanced: a list that fails
		// with the same codes failed for another reason.
		for _, code := range []codes.Code{codes.InvalidArgument, codes.Unimplemented, codes.Internal} {
			c := nsCollector(t, &nsFrontend{
				pages:     [][]*workflowservice.DescribeNamespaceResponse{{describeNS("a", time.Hour)}},
				counts:    func(string, string) int64 { return 3 },
				sample:    []*workflow.WorkflowExecutionInfo{{HistoryLength: 10}},
				sampleErr: status.Error(code, "list failed at 10.0.0.4"),
			}, nil)
			r, err := c.Collect(t.Context())
			require.NoError(t, err)

			n := r.Namespaces[0]
			want := "request failed"
			if code == codes.Unimplemented {
				want = "not supported by this server"
			}
			require.Equal(t, want, n.Error, code.String())
			require.Equal(t, int64(3), *n.StartedInWindow, code.String())
			require.Nil(t, n.MeanHistoryLength, code.String())
			require.Nil(t, n.AvgAps, code.String())
		}
	})

	t.Run("one namespace's failure leaves the others alone", func(t *testing.T) {
		t.Parallel()

		c := nsCollector(t, &nsFrontend{
			pages: [][]*workflowservice.DescribeNamespaceResponse{{describeNS("a", time.Hour), describeNS("b", time.Hour)}},
		}, &nsOperator{err: status.Error(codes.Internal, "db at 10.0.0.9 down")})
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Len(t, r.Namespaces, 2)
		for _, n := range r.Namespaces {
			require.Equal(t, "request failed", n.Error)
		}
	})

	t.Run("a ListNamespaces failure is the namespaces error", func(t *testing.T) {
		t.Parallel()

		c := nsCollector(t, &nsFrontend{
			listErr: status.Error(codes.PermissionDenied, "no"),
		}, nil)
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Empty(t, r.Namespaces)
		require.Equal(t, "permission denied", r.NamespacesError)
		require.Equal(t, "active", r.Cluster.Name)
	})

	t.Run("a repeated page token is the namespaces error", func(t *testing.T) {
		t.Parallel()

		fe := &nsFrontend{nextToken: func(int) []byte { return []byte("same") }}
		r, err := nsCollector(t, fe, nil).Collect(t.Context())
		require.NoError(t, err)
		require.Empty(t, r.Namespaces)
		require.Contains(t, r.NamespacesError, "repeated a page token")
		require.Equal(t, 2, fe.listCalls)
	})

	t.Run("pages past the cap are the namespaces error", func(t *testing.T) {
		t.Parallel()

		fe := &nsFrontend{nextToken: func(call int) []byte {
			return fmt.Appendf(nil, "page-%d", call)
		}}
		r, err := nsCollector(t, fe, nil).Collect(t.Context())
		require.NoError(t, err)
		require.Empty(t, r.Namespaces)
		require.Contains(t, r.NamespacesError, "too many pages")
		require.Equal(t, sitedetails.NamespacesMaxPages, fe.listCalls)
	})

	t.Run("no more than four namespace calls run at once", func(t *testing.T) {
		t.Parallel()

		var (
			mu          sync.Mutex
			inFlight    int
			maxInFlight int
		)
		var batch []*workflowservice.DescribeNamespaceResponse
		for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
			batch = append(batch, describeNS(name, time.Hour))
		}
		fe := &nsFrontend{
			pages: [][]*workflowservice.DescribeNamespaceResponse{batch},
			block: func() {
				mu.Lock()
				inFlight++
				maxInFlight = max(maxInFlight, inFlight)
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				inFlight--
				mu.Unlock()
			},
		}
		r, err := nsCollector(t, fe, nil).Collect(t.Context())
		require.NoError(t, err)
		require.Len(t, r.Namespaces, 10)
		require.Positive(t, maxInFlight)
		require.LessOrEqual(t, maxInFlight, 4)
	})
}

func describeNS(name string, retention time.Duration) *workflowservice.DescribeNamespaceResponse {
	return &workflowservice.DescribeNamespaceResponse{
		NamespaceInfo: &namespace.NamespaceInfo{Name: name, State: enumspb.NAMESPACE_STATE_REGISTERED},
		Config: &namespace.NamespaceConfig{
			WorkflowExecutionRetentionTtl: durationpb.New(retention),
		},
	}
}

func nsCollector(t *testing.T, fe *nsFrontend, op *nsOperator) *sitedetails.Collector {
	t.Helper()

	c := newCollector(t)
	fe.fakeFrontend = c.Frontend.(fakeFrontend)
	c.Frontend = fe
	if op == nil {
		op = &nsOperator{}
	}
	op.fakeOperator = c.Operator.(fakeOperator)
	c.Operator = op
	return c
}

func (f *nsFrontend) ListNamespaces(
	_ context.Context,
	req *workflowservice.ListNamespacesRequest,
	_ ...grpc.CallOption,
) (*workflowservice.ListNamespacesResponse, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.nextToken != nil {
		f.mu.Lock()
		f.listCalls++
		call := f.listCalls
		f.mu.Unlock()
		return &workflowservice.ListNamespacesResponse{NextPageToken: f.nextToken(call)}, nil
	}
	page := 0
	if tok := req.GetNextPageToken(); len(tok) > 0 {
		page = int(tok[0])
	}
	resp := &workflowservice.ListNamespacesResponse{Namespaces: f.pages[page]}
	if page+1 < len(f.pages) {
		resp.NextPageToken = []byte{byte(page + 1)}
	}
	return resp, nil
}

func (f *nsFrontend) CountWorkflowExecutions(
	_ context.Context,
	req *workflowservice.CountWorkflowExecutionsRequest,
	_ ...grpc.CallOption,
) (*workflowservice.CountWorkflowExecutionsResponse, error) {
	f.mu.Lock()
	f.queries = append(f.queries, req.GetQuery())
	f.mu.Unlock()
	if f.block != nil {
		f.block()
	}
	if f.countErr != nil {
		return nil, f.countErr
	}
	var n int64
	if f.counts != nil {
		n = f.counts(req.GetNamespace(), req.GetQuery())
	}
	return &workflowservice.CountWorkflowExecutionsResponse{Count: n}, nil
}

func (f *nsFrontend) ListWorkflowExecutions(
	_ context.Context,
	req *workflowservice.ListWorkflowExecutionsRequest,
	_ ...grpc.CallOption,
) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	f.mu.Lock()
	f.queries = append(f.queries, req.GetQuery())
	f.mu.Unlock()
	if req.GetPageSize() != 100 {
		return nil, status.Errorf(codes.InvalidArgument, "page size %d", req.GetPageSize())
	}
	if f.block != nil {
		f.block()
	}
	if f.countErr != nil {
		return nil, f.countErr
	}
	if f.sampleErr != nil {
		return nil, f.sampleErr
	}
	return &workflowservice.ListWorkflowExecutionsResponse{Executions: f.sample}, nil
}

func (o *nsOperator) ListSearchAttributes(
	_ context.Context,
	req *operatorservice.ListSearchAttributesRequest,
	_ ...grpc.CallOption,
) (*operatorservice.ListSearchAttributesResponse, error) {
	if o.err != nil {
		return nil, o.err
	}
	attrs := map[string]enumspb.IndexedValueType{}
	for i := range o.attrs[req.GetNamespace()] {
		attrs[string(rune('a'+i))] = enumspb.INDEXED_VALUE_TYPE_KEYWORD
	}
	return &operatorservice.ListSearchAttributesResponse{CustomAttributes: attrs}, nil
}
