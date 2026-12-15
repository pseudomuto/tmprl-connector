// Package temporalclusters reconciles TemporalClusters into the objects of a
// managed Temporal cluster: a certificate authority and TLS leaves, the
// server config, the database schema Job, the Services, and the server and
// UI Deployments.
//
// It acts only in the operator's managed namespaces and only for a cluster
// its Site (clusters.Check) allows. It sets no owner references, so a
// cluster that loses its authority, or is deleted, freezes in place rather
// than being deleted (ADR-0016). It never reads the database password: the
// Pods reach it through secretKeyRef, and the operator only checks the
// database Secret has the keys the cluster needs.
package temporalclusters
