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
// neither evaluates nor expires it; it re-reads it on a nudge or a recorded
// report, and fails it once the site has sent no report on it for
// store.TaskReportTimeout. It ends when the task has finished or its row is
// gone.
//
// The data plane sends each of a site's reports on a task to the task's
// workflow as a taskwf.ReportUpdate, with update-with-start, and the
// workflow records it with store.ReportTask. The handler is registered
// before the workflow's first activity, so a report reaching a workflow that
// is about to end, or one started only to receive it, is still recorded (or
// refused) before the workflow completes. Once the workflow has read its
// task, its update validator rejects a report from any other site before it
// reaches the store; before that, the store's own check refuses it.
//
// Its activities take only IDs and change a task only through the store's
// guarded transitions, since anything holding the namespace's credentials
// can schedule them. The one exception is RecordReport, which also takes the
// report: its authority is the reporting site, and the store checks that
// site owns the task and may make the move.
//
// The workflow continues as new, with no input, when Temporal suggests it,
// waking from a wait to do so.
package task
