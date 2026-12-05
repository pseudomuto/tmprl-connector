// Package sitedetails collects the get-site-details report: a self-hosted
// Temporal cluster's version, topology, namespaces, and throughput, for
// sizing a move to Temporal Cloud. Each section is collected on its own, so
// one that fails records a fixed error and the rest still go out.
//
// Every call to the cluster's APIs has its own 30-second timeout, and every
// Prometheus query its own 2 minutes, so one slow namespace or query can't
// use up the run. One that times out fails like any other request; only
// GetClusterInfo failing fails the report.
//
// # Metrics
//
// Confirmed against the temporalio/temporal 1.10.1 CLI image (Server 1.32.2)
// running `server start-dev --metrics-port 9233`, scraped by the kind
// cluster's Prometheus v3.16.0 (hack/cluster/infra/prometheus.yaml).
//
// The per-namespace action counter is `action`, a counter with no `_total`
// suffix, labeled action_type, namespace, operation, and service_name. For
// example:
//
//	action{action_type="grpc_StartWorkflowExecution",namespace="default",operation="StartWorkflowExecution",service_name="frontend"} 5
//
// Throughput comes from this counter. The report asks for `action` first and,
// if none of its queries return a series, for `action_total`, which a server
// configured with the opentelemetry framework emits instead (unless
// withoutCounterSuffix is set). Per namespace, the average is the window's
// increase over the coverage (below). The total average is the sum of every
// per-namespace row, so it isn't queried on its own; it's unknown when a row
// isn't a number. The peak, per namespace and in total, is the highest
// 5-minute rate sampled every step, or the current 5-minute rate when that's
// higher (a burst since the last sample). The step is the window over 720,
// rounded up to whole minutes and at least 5m (14m for 7 days, 60m for 30),
// so a long window costs Prometheus no more points than a short one; a burst
// shorter than the step can fall between samples. Each query has its own
// 2-minute timeout. Every window is whole seconds ("604800s"), since PromQL
// rejects time.Duration's "168h0m0s". Prometheus 3 notes that `action`
// "might not be a counter" in rate queries because of the missing suffix;
// that's informational and the query still succeeds. The totals cover the
// whole cluster, temporal-system included.
//
// Prometheus can hold less than the window (its retention, or a server that
// started since), so the averages divide by the coverage instead of the
// window: the time since the counter's oldest sample in the window
// (`min(min_over_time(timestamp(action)[<window>s:<step>]))`), in whole
// seconds and at most the window. A counter younger than one step can have no
// sample at any step, so when that returns nothing and the step is over 5m,
// it's retried over the last step every 5m (`[<step>s:5m]`). When it's still
// unknown, the coverage is the window. The report's throughput.coverage says
// which it was.
//
// The namespace label is not always the namespace's name: the server's
// default metrics framework (tally) replaces every character outside
// [A-Za-z0-9_] in label values with "_", so "probe-ns" is
// namespace="probe_ns", "probe.dot.ns" is namespace="probe_dot_ns", and the
// system namespace is namespace="temporal_system". The opentelemetry
// framework doesn't sanitize. So a name with a character tally would replace
// matches a series carrying the name itself, which tally can't produce;
// otherwise it matches its sanitized name, unless another namespace,
// temporal-system included, sanitizes the same way, in which case they share
// one series and neither is measured.
//
// Every namespace gets an estimate when Prometheus isn't configured, has no
// series for either name (throughput.error is "metric not found"), or fails a
// query ("prometheus query failed"), and so does any namespace that isn't
// measured. Each namespace's apsSource says which it got ("prometheus" or
// "estimate", left out when its APS is unknown), so a measured report still
// shows the namespaces it estimated. The estimate is the workflows started
// in the namespace's span times their mean history length, over the span,
// and no peak is known. The span is the window, or the namespace's retention
// when that's shorter: closed workflows are deleted after the retention, so
// counting further back would miss them. A namespace counted over less than
// the window says so in countedOver. Without measured totals, the total sums
// the known averages and throughput.source is "estimate".
//
// The mean history length comes from one page of the workflows that closed
// in the span. Only a failed count means the visibility store can't count
// ("advanced visibility isn't enabled"); a sample that fails after the
// counts worked is any other request failure, and leaves the mean unknown.
//
// The build-info metric is `build_information`, a gauge of 1 per service
// (service_name is frontend, history, matching, or worker), labeled
// build_version, build_date, build_platform, git_revision, and go_version.
// The version label is build_version and is sanitized too ("1.32.2" is
// build_version="1_32_2"), so turn "_" back into "." before reporting it.
// For example:
//
//	build_information{build_date="2026_11_13T16_55_40Z",build_platform="arm64",build_version="1_32_2",git_revision="915a6e982d587c8b40feb3d82c3d8947c8e9e742",go_version="go1_26_11",service_name="frontend"} 1
//
// There's one series per service per process (Prometheus adds instance), so
// the report counts the instances per build_version, which is the number of
// processes running each version. Without the metric, the versions are the
// frontend's version alone, with nodes null: the API can't tell which node
// runs which version.
//
// Neither `service_requests` (every RPC, polls included) nor
// `state_transition_count` is an action count, so they aren't used.
//
// # Admin API
//
// AdminService (DescribeCluster, for node counts per role) is defined by
// the server module, go.temporal.io/server/api/adminservice/v1. Importing
// it from v1.32.2, the latest release, also raises
// github.com/go-jose/go-jose/v4 from v4.1.4 to v4.1.6, a direct requirement
// of this module, so we don't import it. Instead, a minimal wire-compatible
// proto mirrors only what the report reads, from the server's protos at
// v1.32.2:
//
//   - service temporal.server.api.adminservice.v1.AdminService, method
//     DescribeCluster (full name
//     /temporal.server.api.adminservice.v1.AdminService/DescribeCluster)
//   - DescribeClusterRequest: cluster_name = 1 (string, left empty)
//   - DescribeClusterResponse: membership_info = 3
//     (temporal.server.api.cluster.v1.MembershipInfo)
//   - MembershipInfo: rings = 3 (repeated RingInfo)
//   - RingInfo: role = 1 (string), member_count = 2 (int32)
//
// Role is the service name ("frontend", "internal-frontend", "history",
// "matching", "worker"). The mirror leaves out every field that holds
// member addresses (MembershipInfo.current_host = 1 and
// reachable_members = 2, RingInfo.members = 3), so they're never decoded
// into anything the report could carry.
package sitedetails
