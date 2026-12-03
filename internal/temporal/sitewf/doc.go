// Package sitewf is the contract for each site's entity workflow, shared by
// the control plane, which runs the workflow, and the data plane, which
// sends it heartbeats.
//
// Every site has one long-running workflow with the ID WorkflowID(account,
// site). The workflow takes its account and site only from that ID, never from
// its input or from an update's arguments, so a caller can only ever reach the
// site it names in the ID. Client wraps the two calls the planes make: the
// data plane sends each heartbeat as an update-with-start, which starts the
// workflow if it isn't running, and the control plane ends the workflow when
// a site is deleted.
package sitewf
