// Package temporal holds the Temporal client configuration and constructor
// shared by the control plane server, the data plane, and the control plane
// worker.
//
// Every process that talks to Temporal builds its client from a Config with
// NewClient, which is lazy: nothing connects until the first call, so a
// Temporal outage never stops a process from starting. Only the worker
// executes workflows and activities (on TaskQueue). The servers don't: the
// data plane sends update-with-start heartbeats to site workflows, and the
// control plane server terminates a site's workflow when the site is
// deleted.
package temporal
