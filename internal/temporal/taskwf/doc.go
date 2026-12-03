// Package taskwf is the contract for each task's entity workflow, shared by
// the control plane's server, which starts and nudges task workflows, and its
// worker, which runs them.
//
// Every task has one workflow with the ID WorkflowID(account, task). The
// workflow takes its account and task only from that ID and has no input, so
// whatever starts it can only name a task, never describe one: the workflow
// reads the task from its row in Postgres and ends if there's none. A nudge
// (NudgeSignal) carries no payload; it only tells the workflow to re-read the
// row.
package taskwf
