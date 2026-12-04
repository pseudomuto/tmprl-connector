// Package tasks contains the reconciler for the Task custom resource: it
// runs each task the Site reconciler delivered as a Job in the operator's
// task namespace and reports its progress to the data plane.
//
// A Task moves one step per reconcile, and its status is written after
// each:
//
//  1. A new Task is reported ACCEPTED.
//  2. An Accepted Task's manifest is checked (tasks.BuildJob, against its
//     Site's allowed images and ServiceAccount), then each permission it
//     asked for is checked against that ServiceAccount with a
//     SubjectAccessReview. A refusal reports FAILED and nothing runs.
//     Otherwise the operator creates the empty result Secret and the Job,
//     both owned by the Task, and reports RUNNING.
//  3. A Running Task's Job is watched. When it finishes, the result the
//     task wrote to its Secret is checked and SUCCEEDED or FAILED is
//     reported. Until then RUNNING is reported again every hour.
//  4. A Task with spec.cancel that hasn't finished has its Job deleted and
//     is reported CANCELLED.
//  5. A finished Task is deleted, with its Job and result Secret, once its
//     retention has passed since it finished.
//
// A phase changes only when the data plane acknowledges the report, so a
// report that fails is worked out again and retried, and a Task is never
// finished, nor deleted, before its final report is acknowledged. A report
// answered NotFound or FailedPrecondition (dataplane.ErrTaskGone) means the
// control plane already finished the task: the operator deletes its Job,
// stops reporting, and marks the Task Ended.
//
// A Task is always reported with its own Site's credentials. When the Site
// is missing or its credentials are unusable or for another site, nothing
// is reported and the Task waits, with a Reported condition saying why.
//
// Reasons sent to the data plane are fixed, or come from tasks.BuildJob's
// RejectedError, the denied permission, or the Job's failure message, and
// are capped at 1024 characters. Internal errors never reach the data plane.
package tasks
