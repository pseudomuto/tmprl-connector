// Package task runs each task's entity workflow on the control plane worker.
//
// A task's workflow (ID taskwf.WorkflowID) is started by CreateTask once the
// task's row is written, and has no input: it takes the task's account and
// ID only from its own workflow ID and reads everything else from Postgres,
// so a workflow started by anything else finds no row and ends. While the
// task waits for its site, the workflow keeps it BLOCKED (with the reason) or
// PENDING according to the site's last reported status, re-reading both on
// every taskwf.NudgeSignal, and expires it once store.TaskDeliveryDeadline
// has passed. Once the site takes the task past waiting, the workflow
// neither evaluates nor expires it, and only re-reads it on a nudge. It ends
// when the task has finished or its row is gone.
//
// Its activities take only IDs and change a task only through the store's
// guarded transitions, since anything holding the namespace's credentials
// can schedule them.
//
// The workflow continues as new, with no input, when Temporal suggests it.
package task
