// Package checks holds the site health monitor's checks on a Site's
// Temporal cluster. Each is a pure function of a Target and returns a state
// with a fixed reason; callers log causes, never report them.
//
//   - frontend: GetSystemInfo answers.
//   - membership: DescribeCluster shows members for frontend, history, and
//     matching; with Prometheus, membership_changed_count (emitted only by
//     history hosts) rising more than 10 in 5m on any one host is DEGRADED.
//   - persistence: p99 of persistence_latency_bucket over 2m (DEGRADED over
//     1s, UNHEALTHY over 5s) and persistence_errors over persistence_requests
//     (DEGRADED over 1%, UNHEALTHY over 10%).
//   - shards: shards moved in 5m, the larger of sharditem_removed_count (a
//     host gave one up) and sharditem_created_count (a host took one over):
//     DEGRADED for any, UNHEALTHY for as many as numshards_gauge sums to.
//     increase() only sees a counter grow within one process, so a host
//     that crashes in a multi-host cluster shows up through the hosts that
//     take over its shards, but a restarted host's own startup acquisitions
//     (a new series) don't: a single history host restarting, or a full
//     restart, isn't seen here. Membership covers a history outage. Neither
//     counter exists until a shard first moves, so absence counts as zero.
//   - backlog: approximate_backlog_age_seconds (DEGRADED over 60s, UNHEALTHY
//     over 300s).
//
// The Prometheus checks first make sure Prometheus has this cluster's
// metrics (build_information under the Site's selector), so a Prometheus
// that scrapes another cluster reports UNKNOWN, never HEALTHY; WithPreflight
// runs that query once for every check in a run. A frontend that can't be
// reached in time (a deadline or Unavailable) is UNHEALTHY, from both the
// frontend and membership checks. The metric
// names were confirmed against Temporal server 1.32.3 in the kind dev
// cluster's site Temporal; the thresholds are opinionated defaults.
package checks
