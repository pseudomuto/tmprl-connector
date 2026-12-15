// Package clusters holds the operator's rules for managed Temporal clusters
// that don't need the API server: which namespaces they may live in, which
// Site owns each one, and the gate (Check) that holds a TemporalCluster to its
// Site's limits before anything is built.
//
// The operator's managed namespaces come from --managed-namespaces, which the
// chart sets from temporal.managedNamespaces. They're never the operator's
// own namespace (the site credentials), the task namespace, or the monitor
// namespace, and the chart gives the operator only Roles in them. A Site
// uses one by listing it in spec.clusters.namespaces, and when several Sites
// list the same one, the oldest owns it. See ADR-0016.
package clusters
