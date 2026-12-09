package sitedetails_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

// measured is a cluster Prometheus measured. The total average isn't
// queried: it's the sum of the per-namespace rows, temporal_system
// included (2.5 + 1 + 0.5).
var measured = promData{
	nsAvg:     vector(map[string]float64{"orders": 2.5, "probe_ns": 1, "temporal_system": 0.5}),
	nsPeak:    vector(map[string]float64{"orders": 10, "probe_ns": 4, "temporal_system": 1}),
	totalPeak: vector(map[string]float64{"": 15}),
}

type (
	fakeProm struct {
		respond func(query string) (model.Value, error)

		mu      sync.Mutex
		queries []string
		times   []time.Time
		// timeouts is how long each query had before its deadline, or
		// zero when it had none.
		timeouts []time.Duration
	}

	// promData is what each throughput query returns.
	promData struct {
		nsAvg, nsPeak, totalPeak model.Vector

		// nsNow and totalNow are the current 5-minute rates.
		nsNow, totalNow model.Vector

		// oldest is the coverage query's result, the oldest sample's Unix
		// time in seconds; nil gives no series. oldestRetry is the
		// retry's, over the last step at a 5-minute resolution.
		oldest, oldestRetry model.Vector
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
			`max_over_time((sum by (namespace) (rate(action[5m])))[604800s:14m])`)
		require.Contains(t, prom.queries,
			`max_over_time((sum(rate(action[5m])))[604800s:14m])`)
		require.Contains(t, prom.queries, `sum by (namespace) (rate(action[5m]))`)
		require.Contains(t, prom.queries, `sum(rate(action[5m]))`)
	})

	t.Run("the step grows with the window", func(t *testing.T) {
		t.Parallel()

		// window/720, rounded up to whole minutes, and at least 5m.
		for _, tc := range []struct {
			window time.Duration
			w      string
			step   string
		}{
			{window: 720 * time.Hour, w: "2592000s", step: "60m"},
			{window: 168 * time.Hour, w: "604800s", step: "14m"},
			{window: 100 * time.Hour, w: "360000s", step: "9m"}, // 8.33m
			{window: time.Hour, w: "3600s", step: "5m"},
		} {
			prom := &fakeProm{}
			c := tpCollector(t, "orders")
			c.Window = tc.window
			c.Prometheus = prom
			_, err := c.Collect(t.Context())
			require.NoError(t, err)

			require.Contains(t, prom.queries,
				`min(min_over_time(timestamp(action)[`+tc.w+`:`+tc.step+`]))`, tc.window)
			require.Contains(t, prom.queries,
				`max_over_time((sum by (namespace) (rate(action[5m])))[`+tc.w+`:`+tc.step+`])`, tc.window)
			require.Contains(t, prom.queries,
				`max_over_time((sum(rate(action[5m])))[`+tc.w+`:`+tc.step+`])`, tc.window)
		}
	})

	t.Run("the total average is the sum of the namespace rows", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{respond: actionResponder("action", measured)}
		c := tpCollector(t, "orders")
		c.Prometheus = prom
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		for _, q := range prom.queries {
			require.NotContains(t, q, "sum(increase(", "no total average query")
		}
		// orders, probe_ns, and temporal_system, though only orders is a
		// namespace in the report.
		require.Equal(t, "prometheus", r.Throughput.Source)
		require.Equal(t, 4.0, *r.Throughput.TotalAvgAps)
	})

	t.Run("a peak below the current rate is the current rate", func(t *testing.T) {
		t.Parallel()

		// The subquery samples every step, so a burst since its last
		// sample only shows in the current rate.
		d := measured
		d.nsNow = vector(map[string]float64{"orders": 12, "probe_ns": 3})
		d.totalNow = vector(map[string]float64{"": 20})
		c := tpCollector(t, "orders", "probe-ns", "fresh")
		d.nsNow = append(d.nsNow, vector(map[string]float64{"fresh": 0.5})...)
		c.Prometheus = &fakeProm{respond: actionResponder("action", d)}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		byName := namespacesByName(r)
		require.Equal(t, new(12.0), byName["orders"].PeakAps, "the current rate is higher")
		require.Equal(t, new(4.0), byName["probe-ns"].PeakAps, "the peak is higher")
		require.Equal(t, new(0.5), byName["fresh"].PeakAps, "only a current rate")
		require.Equal(t, new(20.0), r.Throughput.TotalPeakAps)
	})

	t.Run("every query has its own timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			prom := &fakeProm{respond: actionResponder("action", measured)}
			c := tpCollector(t, "orders")
			c.Prometheus = prom
			_, err := c.Collect(t.Context())
			require.NoError(t, err)

			require.NotEmpty(t, prom.timeouts)
			for i, d := range prom.timeouts {
				require.Equal(t, 2*time.Minute, d, prom.queries[i])
			}
		})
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
		require.Equal(t, 3.5, *r.Throughput.TotalAvgAps, "the sum of its rows")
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
		c := tpCollector(t, "orders", "payments")
		c.Prometheus = &fakeProm{respond: actionResponder("action", d)}
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		// orders is estimated, and since one row isn't a number there's no
		// measured total: the known averages are added up instead.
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
			`min(min_over_time(timestamp(action)[2592000s:60m]))`)
		require.Contains(t, prom.queries,
			`sum by (namespace) (increase(action[2592000s])) / 1296000`)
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

		require.Contains(t, prom.queries, `sum by (namespace) (increase(action[604800s])) / 5400`)
		require.Equal(t, "5400s", r.Throughput.Coverage)
	})

	t.Run("a counter younger than one step is found by the retry", func(t *testing.T) {
		t.Parallel()

		// No 14m step lands after a 10-minute-old series' first sample, so
		// the coverage is retried over the last step every 5m.
		d := measured
		d.oldestRetry = vector(map[string]float64{"": float64(collectedAt.Add(-10 * time.Minute).Unix())})
		prom := &fakeProm{respond: actionResponder("action", d)}
		c := tpCollector(t, "orders")
		c.Prometheus = prom
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		require.Contains(t, prom.queries, `min(min_over_time(timestamp(action)[604800s:14m]))`)
		require.Contains(t, prom.queries, `min(min_over_time(timestamp(action)[840s:5m]))`)
		require.Contains(t, prom.queries, `sum by (namespace) (increase(action[604800s])) / 600`)
		require.Equal(t, "600s", r.Throughput.Coverage)
	})

	t.Run("a 5m step isn't retried", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{respond: actionResponder("action", measured)}
		c := tpCollector(t, "orders")
		c.Window = time.Hour
		c.Prometheus = prom
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		var coverage []string
		for _, q := range prom.queries {
			if strings.HasPrefix(q, "min(") {
				coverage = append(coverage, q)
			}
		}
		require.Equal(t, []string{`min(min_over_time(timestamp(action)[3600s:5m]))`}, coverage)
		require.Equal(t, "1h", r.Throughput.Coverage)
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

			require.Contains(t, prom.queries,
				`sum by (namespace) (increase(action[604800s])) / 604800`, oldest)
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

	t.Run("versions sort as versions, with unparsable ones last", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{respond: func(q string) (model.Value, error) {
			if !strings.Contains(q, "build_information") {
				return model.Vector{}, nil
			}
			return model.Vector{
				{Metric: model.Metric{"build_version": "1_32_2"}, Value: 1},
				{Metric: model.Metric{"build_version": "1_9_0"}, Value: 1},
				{Metric: model.Metric{"build_version": "1_10_0"}, Value: 1},
				{Metric: model.Metric{"build_version": "1_25_0_rc_1"}, Value: 1},
			}, nil
		}}
		c := newCollector(t)
		c.Prometheus = prom
		c.Selector = `job="temporal"`
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		var got []string
		for _, v := range r.Versions {
			got = append(got, v.Version)
		}
		require.Equal(t, []string{"1.9.0", "1.10.0", "1.32.2", "1.25.0.rc.1"}, got)
	})

	t.Run("versions that compare equal sort as strings", func(t *testing.T) {
		t.Parallel()

		prom := &fakeProm{respond: func(q string) (model.Value, error) {
			if !strings.Contains(q, "build_information") {
				return model.Vector{}, nil
			}
			return model.Vector{
				{Metric: model.Metric{"build_version": "1_0_0"}, Value: 1},
				{Metric: model.Metric{"build_version": "1_0"}, Value: 1},
			}, nil
		}}
		c := newCollector(t)
		c.Prometheus = prom
		c.Selector = `job="temporal"`
		r, err := c.Collect(t.Context())
		require.NoError(t, err)

		var got []string
		for _, v := range r.Versions {
			got = append(got, v.Version)
		}
		require.Equal(t, []string{"1.0", "1.0.0"}, got)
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
	ctx context.Context,
	query string,
	ts time.Time,
	_ ...promv1.Option,
) (model.Value, promv1.Warnings, error) {
	var timeout time.Duration
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}
	p.mu.Lock()
	p.queries = append(p.queries, query)
	p.times = append(p.times, ts)
	p.timeouts = append(p.timeouts, timeout)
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
// other query with no series. A query it doesn't expect fails, so a query
// added or changed shows up as "prometheus query failed".
func actionResponder(metric string, d promData) func(string) (model.Value, error) {
	var (
		mu        sync.Mutex
		coverages int
	)
	orEmpty := func(v model.Vector) (model.Value, error) {
		if v == nil {
			return model.Vector{}, nil
		}
		return v, nil
	}
	return func(q string) (model.Value, error) {
		if !strings.Contains(q, metric+"[") && !strings.Contains(q, metric+"{") &&
			!strings.Contains(q, metric+")") {
			return model.Vector{}, nil
		}
		perNamespace := strings.Contains(q, "by (namespace)")
		switch {
		case strings.HasPrefix(q, "min("):
			mu.Lock()
			coverages++
			first := coverages == 1
			mu.Unlock()
			if first {
				return orEmpty(d.oldest)
			}
			return orEmpty(d.oldestRetry)
		case strings.HasPrefix(q, "max_over_time") && perNamespace:
			return orEmpty(d.nsPeak)
		case strings.HasPrefix(q, "max_over_time"):
			return orEmpty(d.totalPeak)
		case strings.HasPrefix(q, "sum by (namespace) (rate("):
			return orEmpty(d.nsNow)
		case strings.HasPrefix(q, "sum(rate("):
			return orEmpty(d.totalNow)
		case strings.HasPrefix(q, "sum by (namespace) (increase("):
			return orEmpty(d.nsAvg)
		default:
			return nil, fmt.Errorf("unexpected query %q", q)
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
