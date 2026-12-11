// Package checks holds the site health monitor's checks on a Site's
// Temporal cluster. Each is a pure function of a Target and returns a state
// with a fixed reason; callers log causes, never report them.
//
//   - frontend: GetSystemInfo answers.
//   - membership: DescribeCluster shows members for frontend, history, and
//     matching; with Prometheus, membership_changed_count rising more than 10
//     in 5m is DEGRADED.
//   - persistence: p99 of persistence_latency_bucket over 2m (DEGRADED over
//     1s, UNHEALTHY over 5s) and persistence_errors over persistence_requests
//     (DEGRADED over 1%, UNHEALTHY over 10%).
//   - shards: sharditem_removed_count rising over 5m (DEGRADED for any,
//     UNHEALTHY for as many as numshards_gauge sums to). The removed counter
//     doesn't exist until a shard is lost, so its absence counts as zero.
//   - backlog: approximate_backlog_age_seconds (DEGRADED over 60s, UNHEALTHY
//     over 300s).
//
// The Prometheus checks first make sure Prometheus has this cluster's
// metrics (build_information under the Site's selector), so a Prometheus
// that scrapes another cluster reports UNKNOWN, never HEALTHY. The metric
// names were confirmed against Temporal server 1.32.3 in the kind dev
// cluster's site Temporal; the thresholds are opinionated defaults.
package checks
