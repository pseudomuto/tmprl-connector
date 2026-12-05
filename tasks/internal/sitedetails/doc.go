// Package sitedetails collects the get-site-details report: a self-hosted
// Temporal cluster's version, topology, namespaces, and throughput, for
// sizing a move to Temporal Cloud. Each section is collected on its own, so
// one that fails records a fixed error and the rest still go out.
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
// Throughput is sum by (namespace) of its rate. The namespace label is not
// the namespace's name: the server's default metrics framework (tally)
// replaces every character outside [A-Za-z0-9_] in label values with "_", so
// "probe-ns" is namespace="probe_ns", "probe.dot.ns" is
// namespace="probe_dot_ns", and the system namespace is
// namespace="temporal_system". Match a namespace by sanitizing its name the
// same way, and treat two names that sanitize alike as ambiguous. A server
// configured with the opentelemetry framework instead adds `_total` (unless
// withoutCounterSuffix is set) and doesn't sanitize, so select both names
// (`{__name__=~"action|action_total"}`). Prometheus 3 notes that `action`
// "might not be a counter" in rate queries because of the missing suffix;
// that's informational and the query still succeeds.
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
// count by (build_version) counts services, not processes: the dev server's
// single process reports 4. Where each pod runs one service, as in most
// deployments, that's the node count per version. build_age carries the
// same labels.
//
// Fallbacks, both present per namespace in the same scrape:
// `service_requests` (counter; namespace, operation, service_name), which
// counts every RPC including polls and so overstates actions, and
// `state_transition_count` (histogram; `_sum`, `_count`, `_bucket` with
// namespace, namespace_state, operation, service_name). Neither is an
// action count; use them only if `action` is missing, and say so.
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
