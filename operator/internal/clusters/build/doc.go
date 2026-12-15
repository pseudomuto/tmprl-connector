// Package build generates the objects of a managed Temporal cluster from its
// TemporalCluster: the server config, workloads, Services and Jobs.
//
// It owns every name and path the pieces share (Name and the path
// constants), so the objects agree on them without each builder repeating
// them. Nothing here talks to the API server, and no generated config ever
// holds a secret value: the database connection and password come from env
// vars the Pods set from the cluster's database Secret.
package build
