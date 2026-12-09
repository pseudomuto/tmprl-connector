package sitedetails

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/common/model"
	"golang.org/x/mod/semver"
)

const (
	// actionMetric is the server's per-namespace action counter, as its
	// default metrics framework (tally) names it.
	actionMetric = "action"

	// buildInfoMetric is the server's build information gauge, one series
	// per service per process, labeled with its build_version.
	buildInfoMetric = "build_information"

	// rateWindow is the range of every rate, and the smallest step.
	rateWindow = 5 * time.Minute

	// maxSteps bounds how many points a subquery over the window
	// evaluates: the step is the window over this, at least rateWindow.
	maxSteps = 720

	// queryTimeout bounds each Prometheus query on its own.
	queryTimeout = 2 * time.Minute
)

type (
	// throughputQueries are the queries for a counter: per namespace, the
	// average, the peak, and the current rate; in total, the peak and the
	// current rate. The total average is the sum of the per-namespace
	// averages, so it isn't queried.
	throughputQueries struct {
		nsAvg, nsPeak, nsNow, totalPeak, totalNow string
	}

	// measurement is what the throughput queries returned. Each peak is
	// already at least the current rate.
	measurement struct {
		nsAvg, nsPeak       map[string]float64
		totalAvg, totalPeak *float64

		// coverage is what the averages were divided by: the time since
		// the counter's oldest sample in the window, at most the window.
		// coverageFound is false when that wasn't known and it's the
		// window.
		coverage      time.Duration
		coverageFound bool
	}
)

// throughput fills the throughput section and each namespace's APS: from
// Prometheus when it has the action counter, and otherwise from the
// estimate, which says why when Prometheus was asked.
func (c *Collector) throughput(ctx context.Context, namespaces []Namespace) Throughput {
	if c.Prometheus == nil {
		return c.estimate(namespaces, "")
	}

	var m measurement
	for _, metric := range []string{actionMetric, actionMetric + "_total"} {
		var err error
		if m, err = c.measure(ctx, metric); err != nil {
			c.Log.WarnContext(ctx, "measuring throughput", "error", err)
			return c.estimate(namespaces, "prometheus query failed")
		}
		if !m.empty() {
			break
		}
	}
	if m.empty() {
		c.Log.WarnContext(ctx, "measuring throughput: no series for the action counter",
			"selector", c.Selector)
		return c.estimate(namespaces, "metric not found")
	}

	if !m.coverageFound {
		c.Log.WarnContext(ctx, "measuring throughput: the oldest sample is unknown, "+
			"so the averages span the whole window", "selector", c.Selector)
	}

	// The totals cover the whole cluster, temporal-system's actions
	// included, while the namespaces leave it out.
	t := Throughput{Source: "prometheus", TotalAvgAps: m.totalAvg, TotalPeakAps: m.totalPeak}
	if m.totalAvg == nil {
		// Only per-namespace series came back: total what's known instead.
		t = Throughput{Source: "estimate"}
	}
	t.Coverage = formatRetention(m.coverage)
	labels := namespaceLabels(namespaces, m)
	for i := range namespaces {
		ns := &namespaces[i]
		avg, peak := m.lookup(labels[ns.Name])
		if avg == nil && peak == nil {
			estimateNamespace(ns, c.Window)
		} else {
			ns.AvgAps, ns.PeakAps, ns.ApsSource = avg, peak, ""
			if avg != nil {
				ns.ApsSource = "prometheus"
			}
		}
		if m.totalAvg == nil && ns.AvgAps != nil {
			t.TotalAvgAps = addTo(t.TotalAvgAps, *ns.AvgAps)
		}
	}
	return t
}

// versions counts the processes running each server version, from the
// build-info metric. Without it (no Prometheus, a failed query, or no
// series), it's the frontend's version alone with the nodes unknown: the
// API can't tell which node runs which version.
func (c *Collector) versions(ctx context.Context, frontend string) []Version {
	if c.Prometheus != nil {
		vec, err := c.query(ctx, fmt.Sprintf(
			"count by (build_version) (count by (build_version, instance) (%s))",
			c.selected(buildInfoMetric)))
		if err != nil {
			c.Log.WarnContext(ctx, "counting the server versions", "error", err)
		}
		if out := versionCounts(vec); len(out) > 0 {
			return out
		}
	}
	return []Version{{Version: frontend}}
}

// estimate fills each namespace's average APS from its workflows (see
// estimateNamespace). The total is the sum of the known averages, unknown
// when there are none, and no peak is known.
func (c *Collector) estimate(namespaces []Namespace, reason string) Throughput {
	t := Throughput{Source: "estimate", Error: reason}
	for i := range namespaces {
		ns := &namespaces[i]
		estimateNamespace(ns, c.Window)
		if ns.AvgAps != nil {
			t.TotalAvgAps = addTo(t.TotalAvgAps, *ns.AvgAps)
		}
	}
	return t
}

// measure runs the throughput queries on metric. The per-namespace rates
// are keyed by the namespace label's value.
//
// The total average is the sum of every per-namespace row, temporal_system
// and any series without a namespace included, which is the cluster's
// average without a query over every series of the window. It's unknown
// when a row isn't a number, since the sum would leave that row out.
//
// The peaks are sampled every step, so a burst since the last sample would
// be missed: each is at least the current rate.
func (c *Collector) measure(ctx context.Context, metric string) (measurement, error) {
	var (
		m        measurement
		err      error
		complete bool
	)
	if m.coverage, m.coverageFound, err = c.coverage(ctx, metric); err != nil {
		return measurement{}, err
	}
	q := c.queries(metric, m.coverage)
	if m.nsAvg, complete, err = c.perNamespace(ctx, q.nsAvg); err != nil {
		return measurement{}, err
	}
	if complete && len(m.nsAvg) > 0 {
		var sum float64
		for _, v := range m.nsAvg {
			sum += v
		}
		m.totalAvg = &sum
	}

	if m.nsPeak, _, err = c.perNamespace(ctx, q.nsPeak); err != nil {
		return measurement{}, err
	}
	now, _, err := c.perNamespace(ctx, q.nsNow)
	if err != nil {
		return measurement{}, err
	}
	for ns, v := range now {
		if p, ok := m.nsPeak[ns]; !ok || v > p {
			m.nsPeak[ns] = v
		}
	}

	if m.totalPeak, err = c.total(ctx, q.totalPeak); err != nil {
		return measurement{}, err
	}
	totalNow, err := c.total(ctx, q.totalNow)
	if err != nil {
		return measurement{}, err
	}
	if totalNow != nil && (m.totalPeak == nil || *totalNow > *m.totalPeak) {
		m.totalPeak = totalNow
	}
	return m, nil
}

// coverage is how much of the window Prometheus holds metric for: the time
// since its oldest sample in the window, in whole seconds and at most the
// window. Prometheus can hold less than the window (a 15-day retention and a
// 30-day window, say), and dividing that data's increase by the whole window
// would understate the rate.
//
// The subquery samples every step, so a counter younger than one step can
// have no sample at any of them: then it's retried over the last step at
// rateWindow. It's the window, and not found, when neither returns a usable
// time.
func (c *Collector) coverage(ctx context.Context, metric string) (time.Duration, bool, error) {
	w := c.Window.Truncate(time.Second)
	step := c.step()
	oldest, ok, err := c.oldest(ctx, metric, w, step)
	if err == nil && !ok && step > rateWindow {
		oldest, ok, err = c.oldest(ctx, metric, step, rateWindow)
	}
	if err != nil || !ok {
		return w, false, err
	}
	now := c.Now()
	elapsed := float64(now.Unix()) + float64(now.Nanosecond())/1e9 - oldest
	cov := time.Duration(math.Floor(elapsed)) * time.Second
	if cov <= 0 {
		// The oldest sample isn't before now: nothing to divide by.
		return w, false, nil
	}
	return min(cov, w), true, nil
}

// oldest returns the Unix time of metric's oldest sample over the last
// span, sampled every res, and whether there was a usable one.
func (c *Collector) oldest(
	ctx context.Context,
	metric string,
	span, res time.Duration,
) (float64, bool, error) {
	vec, err := c.query(ctx, fmt.Sprintf("min(min_over_time(timestamp(%s)[%ds:%s]))",
		c.selected(metric), int64(span/time.Second), promMinutes(res)))
	if err != nil || len(vec) == 0 || !isFinite(float64(vec[0].Value)) {
		return 0, false, err
	}
	return float64(vec[0].Value), true, nil
}

// perNamespace runs a query grouped by namespace. Complete is false when a
// row wasn't a number and was left out.
func (c *Collector) perNamespace(
	ctx context.Context,
	query string,
) (out map[string]float64, complete bool, err error) {
	vec, err := c.query(ctx, query)
	if err != nil {
		return nil, false, err
	}
	out = make(map[string]float64, len(vec))
	complete = true
	for _, s := range vec {
		if v := float64(s.Value); isFinite(v) {
			out[string(s.Metric["namespace"])] = v
		} else {
			complete = false
		}
	}
	return out, complete, nil
}

// total runs an ungrouped query. Nil means it returned no series.
func (c *Collector) total(ctx context.Context, query string) (*float64, error) {
	vec, err := c.query(ctx, query)
	if err != nil || len(vec) == 0 {
		return nil, err
	}
	v := float64(vec[0].Value)
	if !isFinite(v) {
		return nil, nil
	}
	return &v, nil
}

// queries builds the throughput queries for metric, with the selector and
// the window in whole seconds (PromQL rejects time.Duration's "168h0m0s").
// The averages divide the window's increase by coverage, the part of the
// window Prometheus holds data for. The peaks are the highest 5-minute rate
// sampled every step.
func (c *Collector) queries(metric string, coverage time.Duration) throughputQueries {
	sel := c.selected(metric)
	w := int64(c.Window / time.Second)
	cov := int64(coverage / time.Second)
	rw, step := promMinutes(rateWindow), promMinutes(c.step())
	return throughputQueries{
		nsAvg: fmt.Sprintf("sum by (namespace) (increase(%s[%ds])) / %d", sel, w, cov),
		nsPeak: fmt.Sprintf("max_over_time((sum by (namespace) (rate(%s[%s])))[%ds:%s])",
			sel, rw, w, step),
		nsNow: fmt.Sprintf("sum by (namespace) (rate(%s[%s]))", sel, rw),
		totalPeak: fmt.Sprintf("max_over_time((sum(rate(%s[%s])))[%ds:%s])",
			sel, rw, w, step),
		totalNow: fmt.Sprintf("sum(rate(%s[%s]))", sel, rw),
	}
}

// step is the resolution of the subqueries over the window: the window over
// maxSteps, rounded up to whole minutes and at least rateWindow, so a long
// window costs Prometheus no more points than a short one.
func (c *Collector) step() time.Duration {
	step := (c.Window/maxSteps + time.Minute - 1).Truncate(time.Minute)
	return max(step, rateWindow)
}

// selected adds the selector to metric, and nothing when there's none.
func (c *Collector) selected(metric string) string {
	if c.Selector == "" {
		return metric
	}
	return metric + "{" + c.Selector + "}"
}

// query runs an instant query at the collection time, under its own
// timeout, and returns its samples. Warnings are only logged.
func (c *Collector) query(ctx context.Context, query string) (model.Vector, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	v, warnings, err := c.Prometheus.Query(ctx, query, c.Now())
	if err != nil {
		return nil, fmt.Errorf("querying prometheus (%s): %w", query, err)
	}
	if len(warnings) > 0 {
		c.Log.WarnContext(ctx, "prometheus warned", "query", query, "warnings", warnings)
	}
	if v == nil {
		return nil, fmt.Errorf("querying prometheus (%s): no result", query)
	}
	vec, ok := v.(model.Vector)
	if !ok {
		return nil, fmt.Errorf("querying prometheus (%s): got a %s, not a vector", query, v.Type())
	}
	return vec, nil
}

// lookup returns the rates measured for a namespace label value. Both are
// nil for an empty label, which namespaceLabels gives an ambiguous name.
func (m measurement) lookup(label string) (avg, peak *float64) {
	if label == "" {
		return nil, nil
	}
	if v, ok := m.nsAvg[label]; ok {
		avg = &v
	}
	if v, ok := m.nsPeak[label]; ok {
		peak = &v
	}
	return avg, peak
}

// has reports whether any per-namespace series carries label.
func (m measurement) has(label string) bool {
	_, avg := m.nsAvg[label]
	_, peak := m.nsPeak[label]
	return avg || peak
}

// empty reports whether every query returned no series.
func (m measurement) empty() bool {
	return len(m.nsAvg) == 0 && len(m.nsPeak) == 0 && m.totalAvg == nil && m.totalPeak == nil
}

// sanitizeLabel replaces every character outside [A-Za-z0-9_] with "_", as
// the server's default metrics framework (tally) does to label values.
func sanitizeLabel(v string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			return r
		default:
			return '_'
		}
	}, v)
}

// namespaceLabels maps each namespace's name to the namespace label value
// its series carry, or "" when that can't be told apart from another's.
//
// The server's default metrics framework (tally) sanitizes label values (see
// sanitizeLabel), so two names that sanitize alike share one series and
// neither is measured; temporal-system counts as one of them, since its
// series are temporal_system. An opentelemetry-framework server doesn't
// sanitize, so a name tally would have changed, as in "probe-ns", is looked
// up as is first: no tally series can carry it.
func namespaceLabels(namespaces []Namespace, m measurement) map[string]string {
	shared := map[string]int{sanitizeLabel(systemNamespace): 1}
	for _, ns := range namespaces {
		shared[sanitizeLabel(ns.Name)]++
	}
	out := make(map[string]string, len(namespaces))
	for _, ns := range namespaces {
		out[ns.Name] = ""
		key := sanitizeLabel(ns.Name)
		if key != ns.Name && m.has(ns.Name) {
			out[ns.Name] = ns.Name
			continue
		}
		if shared[key] == 1 {
			out[ns.Name] = key
		}
	}
	return out
}

// versionCounts reads the version query's samples. The server sanitizes
// build_version like every label value ("1.32.2" is "1_32_2"), so "_" turns
// back into ".". They're sorted by version, newest last, for a stable report.
// A version semver can't parse sorts after the valid ones, by string.
func versionCounts(vec model.Vector) []Version {
	var out []Version
	for _, s := range vec {
		v := string(s.Metric["build_version"])
		if v == "" || !isFinite(float64(s.Value)) {
			continue
		}
		out = append(out, Version{
			Version: strings.ReplaceAll(v, "_", "."),
			Nodes:   new(int(s.Value)),
		})
	}
	slices.SortFunc(out, func(a, b Version) int { return compareVersions(a.Version, b.Version) })
	return out
}

// compareVersions orders semantic versions (without the "v") by version, and
// puts any that aren't valid after the ones that are, ordered as strings.
// Valid versions that compare equal ("1.0" and "1.0.0") also fall back to
// the string order, so the result doesn't depend on the sort's stability.
func compareVersions(a, b string) int {
	okA, okB := semver.IsValid("v"+a), semver.IsValid("v"+b)
	switch {
	case okA && okB:
		return cmp.Or(semver.Compare("v"+a, "v"+b), strings.Compare(a, b))
	case okA:
		return -1
	case okB:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

// estimateNamespace sets ns's average APS to the workflows started in its
// span (the window, or its retention when shorter) times their mean history
// length, spread over that span, and leaves it unknown when either is. No
// peak can be estimated.
func estimateNamespace(ns *Namespace, window time.Duration) {
	ns.AvgAps, ns.PeakAps, ns.ApsSource = nil, nil, ""
	if ns.StartedInWindow == nil || ns.MeanHistoryLength == nil {
		return
	}
	span := ns.span
	if span <= 0 {
		span = window
	}
	aps := float64(*ns.StartedInWindow) * *ns.MeanHistoryLength / span.Seconds()
	ns.AvgAps, ns.ApsSource = &aps, "estimate"
}

// promMinutes writes d as whole minutes, as in "5m", for a PromQL range or
// step. d is always a whole number of minutes here.
func promMinutes(d time.Duration) string {
	return fmt.Sprintf("%dm", d/time.Minute)
}

// addTo adds v to a total that may not have been started yet.
func addTo(total *float64, v float64) *float64 {
	if total == nil {
		return &v
	}
	sum := *total + v
	return &sum
}

// isFinite reports whether v is neither NaN nor infinite, neither of which
// JSON can carry.
func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
