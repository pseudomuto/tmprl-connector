package sitedetails_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"
	"go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

var measured = promData{
	nsAvg:     vector(map[string]float64{"orders": 2.5, "probe_ns": 1, "temporal_system": 0.5}),
	nsPeak:    vector(map[string]float64{"orders": 10, "probe_ns": 4, "temporal_system": 1}),
	totalAvg:  vector(map[string]float64{"": 4}),
	totalPeak: vector(map[string]float64{"": 15}),
}

type (
	fakeProm struct {
		respond func(query string) (model.Value, error)

		mu      sync.Mutex
		queries []string
		times   []time.Time
	}

	// promData is what each throughput query returns.
	promData struct {
		nsAvg, nsPeak, totalAvg, totalPeak model.Vector

		// oldest is the coverage query's result, the oldest sample's Unix
		// time in seconds; nil gives no series.
		oldest model.Vector
	}
)

func TestCollectThroughput(t *testing.T) {
	t.Parallel()

	t.Run("queries use whole seconds", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{}
		c := newCollector(t)
		c.Prometheus = prom
		_, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.NotEmpty(t, prom.queries)
		for _, q := range prom.queries {
			require.NotContains(t, q, "h0m0s", q)
		}
		require.Contains(t, prom.queries,
			`sum by (namespace) (increase(action[604800s])) / 604800`)
		require.Contains(t, prom.queries,
			`max_over_time((sum by (namespace) (rate(action[5m])))[604800s:5m])`)
		require.Contains(t, prom.queries, `sum(increase(action[604800s])) / 604800`)
		require.Contains(t, prom.queries,
			`max_over_time((sum(rate(action[5m])))[604800s:5m])`)
	})

	t.Run("the selector is added to every query", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{}
		c := newCollector(t)
		c.Prometheus = prom
		c.Selector = `job="temporal"`
		_, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.NotEmpty(t, prom.queries)
		for _, q := range prom.queries {
			require.Regexp(t, `(action|action_total|build_information)\{job="temporal"\}`, q)
			require.NotRegexp(t, `(action|action_total|build_information)[\[)]`, q)
		}
	})

	t.Run("measured APS fills each namespace", func(t *testing.T) {
		t.Parallel()

		c := tpCollector(t, "orders", "probe-ns", "quiet")
		c.Prometheus = &fakeProm{respond: actionResponder("action", measured)}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Equal(t, sitedetails.Throughput{
			Source:       "prometheus",
			TotalAvgAps:  new(4.0),
			TotalPeakAps: new(15.0),
			Coverage:     "168h", // no oldest sample: the whole window
		}, r.Throughput)
		byName := namespacesByName(r)
		require.Equal(t, 2.5, *byName["orders"].AvgAps)
		require.Equal(t, 10.0, *byName["orders"].PeakAps)
		require.Equal(t, 1.0, *byName["probe-ns"].AvgAps)
		require.Equal(t, 4.0, *byName["probe-ns"].PeakAps)
	})

	t.Run("an empty result falls back to the estimate and says why", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{}
		c := tpCollector(t, "orders", "payments")
		c.Prometheus = prom
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		// 42 started, 15 events each, over 604800s.
		est := 42.0 * 15 / 604800
		require.Equal(t, sitedetails.Throughput{
			Source:      "estimate",
			TotalAvgAps: new(2 * est),
			Error:       "metric not found",
		}, r.Throughput)
		for _, n := range r.Namespaces {
			require.InDelta(t, est, *n.AvgAps, 1e-12, n.Name)
			require.Nil(t, n.PeakAps, n.Name)
			require.Equal(t, "estimate", n.ApsSource, n.Name)
		}
		require.Contains(t, prom.queries,
			`sum by (namespace) (increase(action_total[604800s])) / 604800`)
	})

	t.Run("action_total is measured when action has no series", func(t *testing.T) {
		t.Parallel()

		// An opentelemetry-framework server: the counter has the _total
		// suffix and label values aren't sanitized.
		otel := measured
		otel.nsAvg = vector(map[string]float64{"orders": 2.5, "probe-ns": 1})
		c := tpCollector(t, "orders", "probe-ns")
		c.Prometheus = &fakeProm{respond: actionResponder("action_total", otel)}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Equal(t, "prometheus", r.Throughput.Source)
		require.Empty(t, r.Throughput.Error)
		require.Equal(t, 4.0, *r.Throughput.TotalAvgAps)
		byName := namespacesByName(r)
		require.Equal(t, 2.5, *byName["orders"].AvgAps)
		require.Equal(t, 1.0, *byName["probe-ns"].AvgAps)
	})

	t.Run("names that sanitize alike are estimated", func(t *testing.T) {
		t.Parallel()

		// probe-ns and probe_ns share the series probe_ns, and a namespace
		// named temporal_system shares temporal-system's.
		c := tpCollector(t, "orders", "probe-ns", "probe_ns", "temporal_system")
		c.Prometheus = &fakeProm{respond: actionResponder("action", measured)}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Equal(t, "prometheus", r.Throughput.Source)
		byName := namespacesByName(r)
		require.Equal(t, 2.5, *byName["orders"].AvgAps)
		for _, name := range []string{"probe-ns", "probe_ns", "temporal_system"} {
			require.InDelta(t, 42.0*15/604800, *byName[name].AvgAps, 1e-12, name)
			require.Nil(t, byName[name].PeakAps, name)
		}
	})

	t.Run("a namespace with no series is estimated", func(t *testing.T) {
		t.Parallel()

		c := tpCollector(t, "orders", "quiet")
		c.Prometheus = &fakeProm{respond: actionResponder("action", measured)}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		byName := namespacesByName(r)
		quiet := byName["quiet"]
		require.InDelta(t, 42.0*15/604800, *quiet.AvgAps, 1e-12)
		require.Nil(t, quiet.PeakAps)
		require.Equal(t, 4.0, *r.Throughput.TotalAvgAps, "the measured total")
		require.Equal(t, "prometheus", r.Throughput.Source)

		// A measured report still says which namespaces were estimated.
		require.Equal(t, "estimate", quiet.ApsSource)
		require.Equal(t, "prometheus", byName["orders"].ApsSource)
	})

	t.Run("a query error reports prometheus query failed and falls back", func(t *testing.T) {
		t.Parallel()

		for _, failing := range []string{"by (namespace) (increase", "max_over_time((sum(rate"} {
			respond := actionResponder("action", measured)
			c := tpCollector(t, "orders")
			c.Prometheus = &fakeProm{respond: func(q string) (model.Value, error) {
				if strings.Contains(q, failing) {
					return nil, errors.New("dial tcp 10.0.0.9:9090: connection refused")
				}
				return respond(q)
			}}
			r, err := c.Collect(t.Context())
			require.NoError(t, err)

			est := 42.0 * 15 / 604800
			require.Equal(t, sitedetails.Throughput{
				Source:      "estimate",
				TotalAvgAps: &est,
				Error:       "prometheus query failed",
			}, r.Throughput, failing)
			require.InDelta(t, est, *r.Namespaces[0].AvgAps, 1e-12)
			require.Nil(t, r.Namespaces[0].PeakAps)
		}
	})

	t.Run("a result that isn't a vector reports prometheus query failed", func(t *testing.T) {
		t.Parallel()

		c := tpCollector(t, "orders")
		c.Prometheus = &fakeProm{respond: func(string) (model.Value, error) {
			return &model.Scalar{Value: 1}, nil
		}}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, "prometheus query failed", r.Throughput.Error)
	})

	t.Run("without prometheus the estimate is used with no error", func(t *testing.T) {
		t.Parallel()

		c := tpCollector(t, "orders", "payments")
		c.Prometheus = nil
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		est := 42.0 * 15 / 604800
		require.Equal(t, sitedetails.Throughput{
			Source:      "estimate",
			TotalAvgAps: new(2 * est),
		}, r.Throughput)
	})

	t.Run("nothing to estimate leaves the total unknown", func(t *testing.T) {
		t.Parallel()

		// Standard visibility: the counts fail, so no namespace has a
		// started count, and the total is unknown rather than 0.
		c := tpCollector(t, "orders")
		c.Frontend.(*nsFrontend).countErr = status.Error(codes.InvalidArgument, "no")
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Equal(t, sitedetails.Throughput{Source: "estimate"}, r.Throughput)
		require.Nil(t, r.Namespaces[0].AvgAps)
		require.Empty(t, r.Namespaces[0].ApsSource, "no APS, so no source")

		raw, err := json.Marshal(r.Throughput)
		require.NoError(t, err)
		require.JSONEq(t,
			`{"source":"estimate","totalAvgAps":null,"totalPeakAps":null,"error":""}`,
			string(raw))
	})

	t.Run("a rate that isn't a number is unknown", func(t *testing.T) {
		t.Parallel()

		d := measured
		d.nsAvg = vector(map[string]float64{"orders": math.NaN(), "payments": 3})
		d.nsPeak = vector(map[string]float64{"orders": math.Inf(1), "payments": 6})
		d.totalAvg = vector(map[string]float64{"": math.NaN()})
		c := tpCollector(t, "orders", "payments")
		c.Prometheus = &fakeProm{respond: actionResponder("action", d)}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		// orders is estimated, and without a measured total the known
		// averages are added up instead.
		est := 42.0 * 15 / 604800
		byName := namespacesByName(r)
		require.InDelta(t, est, *byName["orders"].AvgAps, 1e-12)
		require.Nil(t, byName["orders"].PeakAps)
		require.Equal(t, 3.0, *byName["payments"].AvgAps)
		require.Equal(t, "prometheus", byName["payments"].ApsSource)
		require.Equal(t, "estimate", byName["orders"].ApsSource)
		require.Equal(t, "estimate", r.Throughput.Source, "the total is a sum, not measured")
		require.InDelta(t, 3+est, *r.Throughput.TotalAvgAps, 1e-12)
		require.Nil(t, r.Throughput.TotalPeakAps)
		_, err = json.Marshal(r)
		require.NoError(t, err)
	})

	t.Run("coverage shorter than the window divides by the coverage and reports it", func(t *testing.T) {
		t.Parallel()

		// Prometheus holds 15 days of a 30-day window.
		d := measured
		d.oldest = vector(map[string]float64{"": float64(collectedAt.Add(-360 * time.Hour).Unix())})
		prom := &fakeProm{respond: actionResponder("action", d)}
		c := tpCollector(t, "orders")
		c.Window = 720 * time.Hour
		c.Prometheus = prom
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Contains(t, prom.queries,
			`min(min_over_time(timestamp(action)[2592000s:5m]))`)
		require.Contains(t, prom.queries,
			`sum by (namespace) (increase(action[2592000s])) / 1296000`)
		require.Contains(t, prom.queries, `sum(increase(action[2592000s])) / 1296000`)
		require.Equal(t, "prometheus", r.Throughput.Source)
		require.Equal(t, "360h", r.Throughput.Coverage)
	})

	t.Run("coverage at least the window uses the window", func(t *testing.T) {
		t.Parallel()

		for _, age := range []time.Duration{168 * time.Hour, 1000 * time.Hour} {
			d := measured
			d.oldest = vector(map[string]float64{"": float64(collectedAt.Add(-age).Unix())})
			prom := &fakeProm{respond: actionResponder("action", d)}
			c := tpCollector(t, "orders")
			c.Prometheus = prom
			r, err := c.Collect(t.Context())
			require.NoError(t, err)

			require.Contains(t, prom.queries,
				`sum by (namespace) (increase(action[604800s])) / 604800`, age)
			require.Contains(t, prom.queries, `sum(increase(action[604800s])) / 604800`, age)
			require.Equal(t, "168h", r.Throughput.Coverage, age)
		}
	})

	t.Run("coverage that isn't whole hours is whole seconds", func(t *testing.T) {
		t.Parallel()

		d := measured
		d.oldest = vector(map[string]float64{"": float64(collectedAt.Unix()) - 5400.7})
		prom := &fakeProm{respond: actionResponder("action", d)}
		c := tpCollector(t, "orders")
		c.Prometheus = prom
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Contains(t, prom.queries, `sum(increase(action[604800s])) / 5400`)
		require.Equal(t, "5400s", r.Throughput.Coverage)
	})

	t.Run("an unusable oldest sample uses the window", func(t *testing.T) {
		t.Parallel()

		future := float64(collectedAt.Add(time.Hour).Unix())
		for _, oldest := range []float64{math.NaN(), math.Inf(-1), future} {
			d := measured
			d.oldest = vector(map[string]float64{"": oldest})
			prom := &fakeProm{respond: actionResponder("action", d)}
			c := tpCollector(t, "orders")
			c.Prometheus = prom
			r, err := c.Collect(t.Context())
			require.NoError(t, err)

			require.Contains(t, prom.queries, `sum(increase(action[604800s])) / 604800`, oldest)
			require.Equal(t, "168h", r.Throughput.Coverage, oldest)
		}
	})

	t.Run("no result and no error reports prometheus query failed", func(t *testing.T) {
		t.Parallel()

		c := tpCollector(t, "orders")
		c.Prometheus = &fakeProm{respond: func(string) (model.Value, error) { return nil, nil }}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, "prometheus query failed", r.Throughput.Error)
		require.Equal(t, []sitedetails.Version{{Version: "1.29.1"}}, r.Versions)
	})

	t.Run("every query is evaluated at the collection time", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{}
		c := newCollector(t)
		c.Prometheus = prom
		_, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.NotEmpty(t, prom.times)
		for _, ts := range prom.times {
			require.Equal(t, collectedAt, ts)
		}
	})
}

func TestCollectVersions(t *testing.T) {
	t.Parallel()

	t.Run("versions come from the build-info metric", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{respond: func(q string) (model.Value, error) {
			if !strings.Contains(q, "build_information") {
				return model.Vector{}, nil
			}
			return model.Vector{
				{Metric: model.Metric{"build_version": "1_32_2"}, Value: 3},
				{Metric: model.Metric{"build_version": "1_31_0"}, Value: 1},
			}, nil
		}}
		c := newCollector(t)
		c.Prometheus = prom
		c.Selector = `job="temporal"`
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Contains(t, prom.queries,
			`count by (build_version) (count by (build_version, instance) (build_information{job="temporal"}))`)
		require.Equal(t, []sitedetails.Version{
			{Version: "1.31.0", Nodes: new(1)},
			{Version: "1.32.2", Nodes: new(3)},
		}, r.Versions)
	})

	t.Run("without the build-info metric it's the frontend's version", func(t *testing.T) {
		t.Parallel()

		// The API can't tell which node runs which version, so the nodes
		// are unknown rather than every node counted.
		failing := &fakeProm{respond: func(string) (model.Value, error) {
			return nil, errors.New("connection refused")
		}}
		tests := []struct {
			name  string
			prom  sitedetails.PromQuerier
			nodes bool
		}{
			{name: "no prometheus", nodes: true},
			{name: "no series", prom: &fakeProm{}, nodes: true},
			{name: "a failed query", prom: failing, nodes: true},
			{name: "no node counts", prom: &fakeProm{}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				c := newCollector(t)
				c.Prometheus = tc.prom
				if !tc.nodes {
					c.Admin = nil
				}
				r, err := c.Collect(t.Context())
				require.NoError(t, err)
				require.Equal(t, []sitedetails.Version{{Version: "1.29.1"}}, r.Versions)

				raw, err := json.Marshal(r.Versions)
				require.NoError(t, err)
				require.JSONEq(t, `[{"version":"1.29.1","nodes":null}]`, string(raw))
			})
		}
	})
}

func (p *fakeProm) Query(
	_ context.Context,
	query string,
	ts time.Time,
	_ ...promv1.Option,
) (model.Value, promv1.Warnings, error) {
	p.mu.Lock()
	p.queries = append(p.queries, query)
	p.times = append(p.times, ts)
	p.mu.Unlock()
	if p.respond == nil {
		return model.Vector{}, nil, nil
	}
	v, err := p.respond(query)
	return v, nil, err
}

// vector builds a result with one sample per namespace label value; an empty
// label gives a sample with no labels, as a sum without by does.
func vector(values map[string]float64) model.Vector {
	out := model.Vector{}
	for ns, v := range values {
		m := model.Metric{}
		if ns != "" {
			m["namespace"] = model.LabelValue(ns)
		}
		out = append(out, &model.Sample{Metric: m, Value: model.SampleValue(v)})
	}
	return out
}

// actionResponder answers the throughput queries on metric with d, and every
// other query with no series.
func actionResponder(metric string, d promData) func(string) (model.Value, error) {
	return func(q string) (model.Value, error) {
		if !strings.Contains(q, metric+"[") && !strings.Contains(q, metric+"{") &&
			!strings.Contains(q, metric+")") {
			return model.Vector{}, nil
		}
		perNamespace := strings.Contains(q, "by (namespace)")
		switch {
		case strings.HasPrefix(q, "min("):
			if d.oldest == nil {
				return model.Vector{}, nil
			}
			return d.oldest, nil
		case strings.HasPrefix(q, "max_over_time") && perNamespace:
			return d.nsPeak, nil
		case strings.HasPrefix(q, "max_over_time"):
			return d.totalPeak, nil
		case perNamespace:
			return d.nsAvg, nil
		default:
			return d.totalAvg, nil
		}
	}
}

// tpCollector builds a collector whose cluster has the named namespaces, each
// with 42 workflows started in the window and a mean history length of 15,
// and a retention longer than the window.
func tpCollector(t *testing.T, names ...string) *sitedetails.Collector {
	t.Helper()

	var page []*workflowservice.DescribeNamespaceResponse
	for _, n := range names {
		page = append(page, describeNS(n, 720*time.Hour))
	}
	return nsCollector(t, &nsFrontend{
		pages:  [][]*workflowservice.DescribeNamespaceResponse{page},
		counts: func(string, string) int64 { return 42 },
		sample: []*workflow.WorkflowExecutionInfo{{HistoryLength: 10}, {HistoryLength: 20}},
	}, nil)
}

func namespacesByName(r *sitedetails.Report) map[string]sitedetails.Namespace {
	out := map[string]sitedetails.Namespace{}
	for _, n := range r.Namespaces {
		out[n.Name] = n
	}
	return out
}
