package checks_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporalconn/adminpb"
	"github.com/pseudomuto/tmprl-connector/operator/internal/monitor/checks"
)

const selector = `cluster="site"`

type (
	fakeFrontend struct {
		workflowservice.WorkflowServiceClient
		err error
	}

	fakeAdmin struct {
		adminpb.AdminServiceClient
		rings map[string]int32
		err   error
	}

	// fakeProm answers a query with the value of the first key it contains,
	// and an empty vector when none matches.
	fakeProm struct {
		values map[string]float64
		err    error

		mu      sync.Mutex
		queries []string
	}
)

func (f fakeFrontend) GetSystemInfo(context.Context, *workflowservice.GetSystemInfoRequest,
	...grpc.CallOption) (*workflowservice.GetSystemInfoResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &workflowservice.GetSystemInfoResponse{}, nil
}

func (f fakeAdmin) DescribeCluster(context.Context, *adminpb.DescribeClusterRequest,
	...grpc.CallOption) (*adminpb.DescribeClusterResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	var rings []*adminpb.DescribeClusterResponse_MembershipInfo_RingInfo
	for role, n := range f.rings {
		rings = append(rings, adminpb.DescribeClusterResponse_MembershipInfo_RingInfo_builder{
			Role: new(role), MemberCount: new(n),
		}.Build())
	}
	return adminpb.DescribeClusterResponse_builder{
		MembershipInfo: adminpb.DescribeClusterResponse_MembershipInfo_builder{Rings: rings}.Build(),
	}.Build(), nil
}

func (f *fakeProm) Query(_ context.Context, query string, _ time.Time,
	_ ...promv1.Option) (model.Value, promv1.Warnings, error) {
	f.mu.Lock()
	f.queries = append(f.queries, query)
	f.mu.Unlock()

	if f.err != nil {
		return nil, nil, f.err
	}
	for key, v := range f.values {
		if strings.Contains(query, key) {
			return model.Vector{&model.Sample{Value: model.SampleValue(v)}}, nil, nil
		}
	}
	return model.Vector{}, nil, nil
}

func TestAll(t *testing.T) {
	t.Parallel()

	var got []string
	for _, c := range checks.All() {
		got = append(got, c.Name())
	}
	require.Equal(t, []string{"frontend", "membership", "persistence", "shards", "backlog"}, got)
}

func TestFrontend(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want checks.Result
	}{
		{name: "an answering frontend is healthy", want: result(sitehealth.Healthy, "frontend is answering")},
		{
			name: "a frontend that errors is unhealthy",
			err:  errors.New("connection refused to 10.0.0.1:7233"),
			want: result(sitehealth.Unhealthy, "frontend isn't answering"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := check(t, "frontend").Run(t.Context(), checks.Target{Frontend: fakeFrontend{err: tt.err}})
			requireResult(t, tt.want, got)
		})
	}
}

func TestMembership(t *testing.T) {
	t.Parallel()

	all := map[string]int32{"frontend": 1, "history": 2, "matching": 1, "worker": 1}
	without := func(role string) map[string]int32 {
		out := map[string]int32{}
		for k, v := range all {
			if k != role {
				out[k] = v
			}
		}
		return out
	}

	tests := []struct {
		name  string
		rings map[string]int32
		err   error
		prom  *fakeProm
		want  checks.Result
	}{
		{name: "every service with members is healthy", rings: all,
			want: result(sitehealth.Healthy, "every service has members")},
		{name: "no history members is unhealthy", rings: without("history"),
			want: result(sitehealth.Unhealthy, "no history members")},
		{name: "no matching members is unhealthy", rings: without("matching"),
			want: result(sitehealth.Unhealthy, "no matching members")},
		{
			name:  "a zero member count counts as none, frontend first",
			rings: map[string]int32{"frontend": 0, "history": 0, "matching": 1},
			want:  result(sitehealth.Unhealthy, "no frontend members"),
		},
		{name: "an admin error is unknown", err: status.Error(codes.PermissionDenied, "no"),
			want: result(sitehealth.Unknown, "cluster membership isn't available")},
		{name: "a timed out admin call means the frontend isn't answering",
			err:  status.Error(codes.DeadlineExceeded, "slow"),
			want: result(sitehealth.Unhealthy, "frontend isn't answering")},
		{name: "an unavailable frontend isn't answering", err: status.Error(codes.Unavailable, "down"),
			want: result(sitehealth.Unhealthy, "frontend isn't answering")},
		{name: "a context deadline means the frontend isn't answering", err: context.DeadlineExceeded,
			want: result(sitehealth.Unhealthy, "frontend isn't answering")},
		{
			name:  "membership changing often is degraded",
			rings: all,
			prom:  &fakeProm{values: map[string]float64{"build_information": 1, "membership_changed_count": 11}},
			want:  result(sitehealth.Degraded, "history membership is changing often"),
		},
		{
			name:  "ten changes in five minutes is still healthy",
			rings: all,
			prom:  &fakeProm{values: map[string]float64{"build_information": 1, "membership_changed_count": 10}},
			want:  result(sitehealth.Healthy, "every service has members"),
		},
		{
			name:  "a failing prometheus skips the flapping part",
			rings: all,
			prom:  &fakeProm{err: errors.New("down")},
			want:  result(sitehealth.Healthy, "every service has members"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			target := checks.Target{Admin: fakeAdmin{rings: tt.rings, err: tt.err}, Selector: selector}
			if tt.prom != nil {
				target.Prometheus = tt.prom
			}
			requireResult(t, tt.want, check(t, "membership").Run(t.Context(), target))
		})
	}
}

func TestPrometheusPreflight(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		prom *fakeProm
		want checks.Result
	}{
		{name: "no prometheus is unknown", want: result(sitehealth.Unknown, "prometheus isn't configured")},
		{name: "a failing query is unknown", prom: &fakeProm{err: errors.New("down")},
			want: result(sitehealth.Unknown, "prometheus query failed")},
		{name: "no metrics for the cluster is unknown", prom: &fakeProm{values: map[string]float64{}},
			want: result(sitehealth.Unknown, "no metrics for this cluster")},
		{name: "a zero count for the cluster is unknown",
			prom: &fakeProm{values: map[string]float64{"build_information": 0}},
			want: result(sitehealth.Unknown, "no metrics for this cluster")},
	}

	for _, name := range []string{"persistence", "shards", "backlog"} {
		for _, tt := range tests {
			t.Run(name+": "+tt.name, func(t *testing.T) {
				t.Parallel()

				target := checks.Target{Selector: selector}
				if tt.prom != nil {
					target.Prometheus = tt.prom
				}
				requireResult(t, tt.want, check(t, name).Run(t.Context(), target))
			})
		}
	}
}

func TestPersistence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		p99, errRatio float64
		noTraffic     bool
		want          checks.Result
	}{
		{name: "fast and error free is healthy", p99: 0.05, want: result(sitehealth.Healthy, "persistence is healthy")},
		{name: "a p99 of 1s is healthy", p99: 1, want: result(sitehealth.Healthy, "persistence is healthy")},
		{name: "a p99 over 1s is degraded", p99: 1.01, want: result(sitehealth.Degraded, "persistence is slow")},
		{name: "a p99 of 5s is degraded", p99: 5, want: result(sitehealth.Degraded, "persistence is slow")},
		{name: "a p99 over 5s is unhealthy", p99: 5.01, want: result(sitehealth.Unhealthy, "persistence is very slow")},
		{name: "1% errors is healthy", p99: 0.05, errRatio: 0.01,
			want: result(sitehealth.Healthy, "persistence is healthy")},
		{name: "over 1% errors is degraded", p99: 0.05, errRatio: 0.0101,
			want: result(sitehealth.Degraded, "persistence errors are elevated")},
		{name: "over 10% errors is unhealthy", p99: 0.05, errRatio: 0.1001,
			want: result(sitehealth.Unhealthy, "persistence errors are high")},
		{name: "the worse dimension wins", p99: 1.5, errRatio: 0.2,
			want: result(sitehealth.Unhealthy, "persistence errors are high")},
		{name: "on a tie the latency reason wins", p99: 1.5, errRatio: 0.05,
			want: result(sitehealth.Degraded, "persistence is slow")},
		{name: "no traffic is unknown", noTraffic: true,
			want: result(sitehealth.Unknown, "no persistence traffic")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			values := map[string]float64{"build_information": 1, "persistence_latency_bucket": tt.p99,
				"persistence_errors": tt.errRatio}
			if tt.noTraffic {
				values["persistence_latency_bucket"] = math.NaN()
				values["persistence_errors"] = math.NaN()
			}
			prom := &fakeProm{values: values}
			got := check(t, "persistence").Run(t.Context(), checks.Target{Prometheus: prom, Selector: selector})
			requireResult(t, tt.want, got)
			requireSelectorInEveryQuery(t, prom)
		})
	}
}

func TestShards(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		values map[string]float64
		want   checks.Result
	}{
		{name: "no removed shards is stable", values: map[string]float64{"numshards_gauge": 4},
			want: result(sitehealth.Healthy, "shard ownership is stable")},
		{name: "some removed shards is degraded",
			values: map[string]float64{"numshards_gauge": 4, "sharditem_removed_count": 1},
			want:   result(sitehealth.Degraded, "shards are moving between hosts")},
		{name: "every shard removed is unhealthy",
			values: map[string]float64{"numshards_gauge": 4, "sharditem_removed_count": 4},
			want:   result(sitehealth.Unhealthy, "every shard moved recently")},
		{name: "acquired shards are moving",
			values: map[string]float64{"numshards_gauge": 4, "sharditem_created_count": 1},
			want:   result(sitehealth.Degraded, "shards are moving between hosts")},
		{name: "every shard acquired is unhealthy",
			values: map[string]float64{"numshards_gauge": 4, "sharditem_created_count": 4},
			want:   result(sitehealth.Unhealthy, "every shard moved recently")},
		{name: "no shard total is unknown", values: map[string]float64{},
			want: result(sitehealth.Unknown, "no shard metrics")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.values["build_information"] = 1
			prom := &fakeProm{values: tt.values}
			got := check(t, "shards").Run(t.Context(), checks.Target{Prometheus: prom, Selector: selector})
			requireResult(t, tt.want, got)
			requireSelectorInEveryQuery(t, prom)
		})
	}
}

func TestBacklog(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		age  *float64
		want checks.Result
	}{
		{name: "no task queue series is healthy", want: result(sitehealth.Healthy, "no task queue backlog")},
		{name: "60s is low", age: new(60.0), want: result(sitehealth.Healthy, "task queue backlog is low")},
		{name: "61s is backing up", age: new(61.0), want: result(sitehealth.Degraded, "task queues are backing up")},
		{name: "300s is backing up", age: new(300.0), want: result(sitehealth.Degraded, "task queues are backing up")},
		{name: "301s is badly backed up", age: new(301.0),
			want: result(sitehealth.Unhealthy, "task queues are badly backed up")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			values := map[string]float64{"build_information": 1}
			if tt.age != nil {
				values["approximate_backlog_age_seconds"] = *tt.age
			}
			prom := &fakeProm{values: values}
			got := check(t, "backlog").Run(t.Context(), checks.Target{Prometheus: prom, Selector: selector})
			requireResult(t, tt.want, got)
			requireSelectorInEveryQuery(t, prom)
		})
	}
}

func check(t *testing.T, name string) checks.Check {
	t.Helper()

	for _, c := range checks.All() {
		if c.Name() == name {
			return c
		}
	}
	require.FailNow(t, "no check named "+name)
	return nil
}

func result(state sitehealth.State, reason string) checks.Result {
	return checks.Result{State: state, Reason: reason}
}

func requireSelectorInEveryQuery(t *testing.T, prom *fakeProm) {
	t.Helper()

	prom.mu.Lock()
	defer prom.mu.Unlock()
	require.NotEmpty(t, prom.queries)
	for _, q := range prom.queries {
		require.Contains(t, q, selector, "query %q lacks the selector", q)
	}
}

func TestMembershipFlappingIsPerHost(t *testing.T) {
	t.Parallel()

	prom := &fakeProm{values: map[string]float64{"build_information": 1}}
	target := checks.Target{
		Admin:      fakeAdmin{rings: map[string]int32{"frontend": 1, "history": 1, "matching": 1}},
		Prometheus: prom,
		Selector:   selector,
	}
	check(t, "membership").Run(t.Context(), target)

	require.Contains(t, strings.Join(prom.queries, "\n"), "max(increase(membership_changed_count{"+selector+"}[5m]))")
}

func TestCauses(t *testing.T) {
	t.Parallel()

	t.Run("a failed frontend call carries its cause", func(t *testing.T) {
		t.Parallel()

		got := check(t, "frontend").Run(t.Context(), checks.Target{Frontend: fakeFrontend{err: errors.New("refused")}})
		require.ErrorContains(t, got.Cause, "refused")
	})

	t.Run("a failed query carries its cause", func(t *testing.T) {
		t.Parallel()

		got := check(t, "backlog").Run(t.Context(), checks.Target{Prometheus: &fakeProm{err: errors.New("503")}})
		require.ErrorContains(t, got.Cause, "503")
	})

	t.Run("a healthy check has no cause", func(t *testing.T) {
		t.Parallel()

		got := check(t, "frontend").Run(t.Context(), checks.Target{Frontend: fakeFrontend{}})
		require.NoError(t, got.Cause)
	})
}

func TestWithPreflight(t *testing.T) {
	t.Parallel()

	t.Run("the metrics check runs once for every Prometheus check", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{values: map[string]float64{"build_information": 1, "numshards_gauge": 4}}
		target := checks.WithPreflight(t.Context(), checks.Target{Prometheus: prom, Selector: selector})
		for _, name := range []string{"persistence", "shards", "backlog"} {
			check(t, name).Run(t.Context(), target)
		}
		require.Equal(t, 1, countQueries(prom, "build_information"))
	})

	t.Run("no metrics for the cluster skips every Prometheus check", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{values: map[string]float64{}}
		target := checks.WithPreflight(t.Context(), checks.Target{Prometheus: prom, Selector: selector})
		for _, name := range []string{"persistence", "shards", "backlog"} {
			requireResult(t, result(sitehealth.Unknown, "no metrics for this cluster"), check(t, name).Run(t.Context(), target))
		}
		require.Equal(t, 1, countQueries(prom, ""))
	})
}

// requireResult compares a result's state and reason; causes are checked
// separately.
func requireResult(t *testing.T, want, got checks.Result) {
	t.Helper()

	require.Equal(t, want, checks.Result{State: got.State, Reason: got.Reason})
}

func countQueries(prom *fakeProm, substr string) int {
	prom.mu.Lock()
	defer prom.mu.Unlock()
	n := 0
	for _, q := range prom.queries {
		if strings.Contains(q, substr) {
			n++
		}
	}
	return n
}
