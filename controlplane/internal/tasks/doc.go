// Package tasks defines the kinds of task a global admin can create for a
// site, and the rules that decide what happens to a task once it exists.
//
// A task is a constrained Kubernetes Job. Each Kind is Go code: it owns its
// parameters (a protobuf message), the Job it runs, and the permissions that
// Job needs. A Registry only offers kinds with a configured image digest, and
// Registry.Prepare turns a kind and params into the validated manifest the
// operator later runs. Evaluate is the pure rule that decides whether a task
// is blocked or pending, given its site's last reported status.
//
// Nothing here talks to Temporal, the database, or the network.
package tasks
