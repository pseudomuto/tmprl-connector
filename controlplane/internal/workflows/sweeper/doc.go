// Package sweeper runs the task sweeper on the control plane worker: one
// workflow per namespace (ID WorkflowID) that restarts the workflow of every
// unfinished task, so a task never stays unfinished without one.
//
// Two things leave a task like that: the versioning policy, which terminates
// running workflows on an incompatible deploy, and a CreateTask whose start
// failed. Starting a task's workflow (taskwf.Client.Start) is a no-op while
// it runs and starts a fresh run, which picks up from the task's row, once
// it doesn't, so sweeping every unfinished task restarts exactly the lost
// ones.
//
// The workflow sweeps when it starts and then every Interval, and continues
// as new when Temporal suggests it. A failed sweep is logged and isn't
// retried: the next one, an Interval later, covers the same tasks. Postgres
// is the only authority on what to start: the workflow takes no input and no
// signals, and its activity takes no arguments and only lists task keys and
// starts their workflows. Every worker keeps the sweeper running
// (Client.Run): it starts it at once and again every Interval, a no-op while
// one runs, so a sweeper terminated after a deploy comes back within an
// Interval.
//
// Each sweep starts again from the beginning of (account_id, id) order and runs
// within one 30-minute activity (sweepTimeout). A backlog of unfinished tasks
// bigger than one sweep can start in that time would leave the tasks late in
// that order unswept, sweep after sweep. Each start gets taskStartTimeout, so a
// start that hangs fails only its own task: the sweep moves on, and reports it
// with the other failed starts when it ends. While Temporal is degraded a sweep
// slows to that pace instead of stopping at the first hang, and can reach only
// about sweepTimeout / taskStartTimeout tasks. That's acceptable at the current
// scale, since the backlog is bounded: a waiting task expires at
// store.TaskDeliveryDeadline, a delivered one fails once its site is silent for
// store.TaskReportTimeout, and finished tasks are never swept. Revisit it
// (resume where the last sweep stopped, say) if that changes.
package sweeper
